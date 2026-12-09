package cmd_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	public "github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-cli/internal/cmd"
	"github.com/basetenlabs/baseten-go/client"
	"github.com/basetenlabs/baseten-go/client/managementapi"
	"github.com/zalando/go-keyring"
)

// volumeTestTime is what every fixture records, so a test asserting on output
// never has to compute a timestamp.
var volumeTestTime = time.Date(2026, 9, 8, 17, 4, 5, 0, time.UTC)

var (
	tagExpiryTime     = volumeTestTime.Add(12 * time.Hour)
	versionExpiryTime = volumeTestTime.Add(24 * time.Hour)
	volumeExpiryTime  = volumeTestTime.Add(72 * time.Hour)
)

// volumeVersionPayload is one version as the REST API renders it.
var volumeVersionPayload = map[string]any{
	"namespace": "weights", "volume": "llama", "digest": "b3:aaa",
	"version_ref": "bdn:weights/llama@aaa", "sequence": 9, "entry_count": 3,
	"total_size_bytes": 2048, "lifecycle": "ALIVE", "is_head": true,
	"tags": []string{"prod"}, "created_at": volumeTestTime, "volume_sequence": 9,
	"expires_at": versionExpiryTime, "tombstoned_at": nil, "delete_after": nil,
}

// fakeVolumeTransfer stands in for the volume service. It records the options
// each command built from its flags and answers from a manifest the test
// supplies, narrowed the way a real read narrows it, so a listing is judged on
// what the service would actually have returned.
type fakeVolumeTransfer struct {
	t *testing.T

	// Entries is the whole version, before any narrowing, and Contents holds
	// the bytes of whichever entries a test means to read.
	Entries  []client.VolumeEntry
	Contents map[string]string
	Digest   string

	OnProgress func(func(client.VolumeProgress)) error

	PushResult *client.PushVolumeResult
	PullResult *client.PullVolumeResult

	PushOptions     *client.PushVolumeOptions
	PullOptions     *client.PullVolumeOptions
	ManifestOptions *client.FetchVolumeManifestOptions
}

func (f *fakeVolumeTransfer) PushVolume(
	_ context.Context, opts client.PushVolumeOptions,
) (*client.PushVolumeResult, error) {
	f.requireSeams(opts.Hasher, opts.Store)
	f.PushOptions = &opts
	if f.OnProgress != nil {
		if err := f.OnProgress(opts.Progress); err != nil {
			return nil, err
		}
	}
	result := f.PushResult
	if result == nil {
		result = &client.PushVolumeResult{VersionRef: f.versionRef(opts.Ref)}
	}
	return result, nil
}

func (f *fakeVolumeTransfer) PullVolume(
	ctx context.Context, opts client.PullVolumeOptions,
) (*client.PullVolumeResult, error) {
	f.requireSeams(opts.Hasher, opts.Store)
	f.PullOptions = &opts
	if f.OnProgress != nil {
		if err := f.OnProgress(opts.Progress); err != nil {
			return nil, err
		}
	}
	if opts.EntryHandler != nil {
		// A real pull is handed the directories leading to what it selected,
		// as well as the selection itself, so the destination tree can be
		// given their recorded modes.
		delivered := f.selected(opts.Ref, nil)
		for _, entry := range f.Entries {
			if strings.HasPrefix(opts.Ref.Path, entry.Path+"/") {
				delivered = append([]client.VolumeEntry{entry}, delivered...)
			}
		}
		for _, entry := range delivered {
			pulled := client.VolumePulledEntry{
				VolumeEntry: entry,
				Reader:      strings.NewReader(f.Contents[entry.Path]),
			}
			if err := opts.EntryHandler(ctx, pulled); err != nil {
				return nil, err
			}
		}
	}
	result := f.PullResult
	if result == nil {
		result = &client.PullVolumeResult{VersionRef: f.versionRef(opts.Ref)}
	}
	return result, nil
}

func (f *fakeVolumeTransfer) FetchVolumeManifest(
	ctx context.Context, opts client.FetchVolumeManifestOptions,
) (*client.VolumeManifest, error) {
	f.requireSeams(opts.Hasher, opts.Store)
	f.ManifestOptions = &opts
	entries := f.selected(opts.Ref, func(entry client.VolumeEntry) bool {
		return opts.EntryFilter == nil || opts.EntryFilter(ctx, entry)
	})
	return &client.VolumeManifest{
		VersionRef: f.versionRef(opts.Ref),
		EntryCount: int64(len(f.Entries)),
		Entries:    entries,
	}, nil
}

// requireSeams fails the test when a command omitted the hasher or the object
// store, which a real call needs and would reject the options without.
func (f *fakeVolumeTransfer) requireSeams(hasher any, store client.VolumeObjectStore) {
	f.t.Helper()
	if hasher == nil {
		f.t.Error("options carry no Hasher")
	}
	if store == nil {
		f.t.Error("options carry no Store")
	}
}

// versionRef pins the addressed volume to a digest, as every real result does.
func (f *fakeVolumeTransfer) versionRef(ref client.VolumeRef) client.VolumeRef {
	digest := f.Digest
	if digest == "" {
		digest = "b3:a1b2c3d4e5f6"
	}
	return client.VolumeRef{Namespace: ref.Namespace, Volume: ref.Volume, Digest: digest}
}

// selected narrows the version to the entries at or under the ref's path and
// then applies the caller's filter, which is the order and the conjunction the
// real read uses.
func (f *fakeVolumeTransfer) selected(
	ref client.VolumeRef, keep func(client.VolumeEntry) bool,
) []client.VolumeEntry {
	prefix := strings.TrimSuffix(ref.Path, "/")
	entries := make([]client.VolumeEntry, 0, len(f.Entries))
	for _, entry := range f.Entries {
		under := prefix == "" ||
			entry.Path == prefix ||
			strings.HasPrefix(entry.Path, prefix+"/")
		if under && (keep == nil || keep(entry)) {
			entries = append(entries, entry)
		}
	}
	return entries
}

// withVolumeTransfer installs a fake answering from a version with a subtree,
// a symlink, a setuid file, and a directory no record describes, which is
// every shape a listing has to render. Entries are in canonical path order, as
// a real read returns them.
func withVolumeTransfer(t *testing.T, h *CommandHarness) *fakeVolumeTransfer {
	fake := &fakeVolumeTransfer{t: t, Entries: []client.VolumeEntry{
		{Path: "/config", Kind: client.VolumeEntryKindDirectory, Mode: 0o755, ModTime: volumeTestTime},
		{Path: "/config/current", Kind: client.VolumeEntryKindSymlink, Mode: 0o777,
			ModTime: volumeTestTime, LinkTarget: "model.json"},
		{Path: "/config/legacy/old.json", Kind: client.VolumeEntryKindFile, Size: 12,
			Mode: 0o644, ModTime: volumeTestTime},
		{Path: "/config/model.json", Kind: client.VolumeEntryKindFile, Size: 4211,
			Mode: 0o644, ModTime: volumeTestTime},
		{Path: "/config/run.sh", Kind: client.VolumeEntryKindFile, Size: 91,
			Mode: 0o4755, ModTime: volumeTestTime},
		{Path: "/config/tokenizer", Kind: client.VolumeEntryKindDirectory, Mode: 0o755,
			ModTime: volumeTestTime},
		{Path: "/config/tokenizer/vocab.json", Kind: client.VolumeEntryKindFile, Size: 1_912_314,
			Mode: 0o644, ModTime: volumeTestTime},
	}}
	h.Context = cmd.WithVolumeTransfer(h.Context, fake)
	return fake
}

func Test_Volume_Ls_Namespaces(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	// Two pages, to pin that the cursor is walked rather than surfaced.
	m.SetRouteFunc("GET", "/v1/volumes/namespaces", func(w http.ResponseWriter, r *http.Request) {
		page := map[string]any{
			"items":      []string{"weights"},
			"pagination": map[string]any{"has_more": false, "cursor": nil},
		}
		if r.URL.Query().Get("cursor") == "" {
			page = map[string]any{
				"items":      []string{"cli-e2e"},
				"pagination": map[string]any{"has_more": true, "cursor": "next"},
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	})

	h.Require.NoError(h.Execute("volume", "ls"))
	out := h.Stdout.String()
	h.Require.Contains(out, "NAMESPACE")
	h.Require.Contains(out, "bdn:cli-e2e")
	h.Require.Contains(out, "bdn:weights")
}

func Test_Volume_Ls_Namespaces_SchemeOnly(t *testing.T) {
	// A ref with nothing after the scheme names no namespace to list, so it
	// lists them all, which is what a ref built by concatenation produces.
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/volumes/namespaces", 200, map[string]any{
		"items":      []string{"weights"},
		"pagination": map[string]any{"has_more": false},
	})

	h.Require.NoError(h.Execute("volume", "ls", "bdn:"))
	h.Require.Contains(h.Stdout.String(), "bdn:weights")
}

func Test_Volume_Ls_Namespaces_Empty(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/volumes/namespaces", 200, map[string]any{
		"items":      []string{},
		"pagination": map[string]any{"has_more": false},
	})

	h.Require.NoError(h.Execute("volume", "ls"))
	h.Require.Equal("", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "No volume namespaces found.")
}

func Test_Volume_Ls_Namespaces_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/volumes/namespaces", 200, map[string]any{
		"items":      []string{"weights", "cli-e2e"},
		"pagination": map[string]any{"has_more": false},
	})

	h.Require.NoError(h.Execute("volume", "ls", "--output", "json"))
	h.Require.JSONEq(`{"items":["weights","cli-e2e"]}`, h.Stdout.String())
}

func Test_Volume_Ls_Volumes(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/volumes", 200, map[string]any{
		"items": []any{
			map[string]any{
				"name": "llama", "namespace": "weights", "sequence": 7,
				"updated_at": volumeTestTime, "version_ref": "bdn:weights/llama",
				"versions_alive": 4, "versions_tombstoned": 1, "versions_untagged": 0,
				"versions_expiring": 2, "versions_earliest_expires_at": versionExpiryTime,
				"expires_at": volumeExpiryTime,
				// One readable tag out of three, so the partial count is rendered.
				"tag_count": 3,
				"tags": []any{map[string]any{
					"name": "prod", "digest": "b3:aaa", "expires_at": tagExpiryTime,
				}},
				"head": map[string]any{"digest": "b3:aaa", "total_size_bytes": 2048, "created_at": volumeTestTime},
			},
			map[string]any{
				"name": "mistral", "namespace": "weights", "sequence": 1,
				"updated_at": volumeTestTime, "version_ref": "bdn:weights/mistral",
				"versions_alive": 0, "versions_tombstoned": 0, "versions_untagged": 0,
				"versions_expiring": 0, "versions_earliest_expires_at": nil,
				"expires_at": nil, "tag_count": 0, "tags": []any{}, "head": nil,
			},
		},
		"pagination": map[string]any{"has_more": false},
	})

	h.Require.NoError(h.Execute("volume", "ls", "bdn:weights"))
	out := h.Stdout.String()
	h.Require.Contains(out, "HEAD SIZE")
	h.Require.Contains(out, "EXPIRES")
	h.Require.Contains(out, "llama")
	h.Require.Contains(out, "prod (expires "+tagExpiryTime.Format(time.RFC3339)+") (1 of 3)")
	h.Require.Contains(out, "2.0 KiB")
	h.Require.Contains(out, volumeExpiryTime.Format(time.RFC3339))
	h.Require.Regexp(`mistral\s+-\s+-\s+0\s+-\s+2026-09-08T17:04:05Z`, out)
	h.Require.Equal("weights", m.FindCall("GET", "/v1/volumes").Query().Get("namespace"))
}

func Test_Volume_Ls_Entries_Children(t *testing.T) {
	h := NewCommandHarness(t)
	fake := withVolumeTransfer(t, h)

	h.Require.NoError(h.Execute("volume", "ls", "bdn:weights/llama/config"))
	out := h.Stdout.String()
	// Immediate children only, with the names relative to the listed
	// directory and the directory itself absent.
	h.Require.Contains(out, "model.json")
	h.Require.Contains(out, "tokenizer/")
	h.Require.NotContains(out, "vocab.json")
	// A directory no record describes, derived from the path beneath it, so
	// it carries neither a mode nor a modification time.
	h.Require.Contains(out, "legacy/")
	h.Require.Regexp(`legacy/\s+directory\s+-\s+-\s+-`, out)
	// The mode is spelled the way ls spells it, setuid included.
	h.Require.Contains(out, "rwsr-xr-x")
	h.Require.Equal("/config", fake.ManifestOptions.Ref.Path)
}

func Test_Volume_Ls_Entries_Recursive(t *testing.T) {
	h := NewCommandHarness(t)
	withVolumeTransfer(t, h)

	h.Require.NoError(h.Execute("volume", "ls", "--recursive", "bdn:weights/llama/config"))
	out := h.Stdout.String()
	h.Require.Contains(out, "tokenizer/vocab.json")
	h.Require.Contains(out, "legacy/old.json")
	h.Require.Contains(out, "1.8 MiB")
}

func Test_Volume_Ls_Entries_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	withVolumeTransfer(t, h)

	h.Require.NoError(h.Execute("volume", "ls", "bdn:weights/llama/config", "--output", "json"))
	out := h.Stdout.String()
	// Pinned to the digest the read resolved to, and paths are the version's
	// own, so appending one to the version ref names the entry.
	h.Require.Contains(out, `"version_ref": "bdn:weights/llama@b3:a1b2c3d4e5f6"`)
	h.Require.Contains(out, `"path": "/config/model.json"`)
	h.Require.Contains(out, `"mode": "0644"`)
	// The implied directory carries no mode, which is what says it is implied.
	h.Require.Contains(out, `"path": "/config/legacy"`)
}

func Test_Volume_Ls_Entries_Empty(t *testing.T) {
	h := NewCommandHarness(t)
	fake := withVolumeTransfer(t, h)
	fake.Entries = nil

	h.Require.NoError(h.Execute("volume", "ls", "bdn:weights/llama"))
	h.Require.Equal("", h.Stdout.String())
	h.Require.Contains(h.Stderr.String(), "No entries found.")
}

func Test_Volume_Ls_MalformedRef(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("volume", "ls", "weights/llama")
	h.Require.ErrorContains(err, `want a ref beginning "bdn:"`)
}

func Test_Volume_Ls_UntaggedDigest(t *testing.T) {
	// A digest is accepted with or without its algorithm prefix and reaches
	// the read as it was written, since the service resolves either.
	h := NewCommandHarness(t)
	fake := withVolumeTransfer(t, h)
	h.Require.NoError(h.Execute("volume", "ls", "bdn:weights/llama@a1b2c3d4e5f6"))
	h.Require.Equal("a1b2c3d4e5f6", fake.ManifestOptions.Ref.Digest)
	// What comes back is the version the read resolved to, spelled whole.
	h.Require.Contains(h.Stdout.String(), "config/")
}

func Test_Volume_Ls_LegacyScheme(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("volume", "ls", "bdn://weights/llama")
	h.Require.ErrorContains(err, "bdn:// is not supported")
}

func Test_Volume_Stat_Namespace(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("volume", "stat", "bdn:weights")
	h.Require.ErrorContains(err, "names a namespace, which has nothing to describe")
}

func Test_Volume_Stat_Volume(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/volumes/weights/llama", 200, map[string]any{
		"name": "llama", "namespace": "weights", "sequence": 7,
		"updated_at": volumeTestTime, "version_ref": "bdn:weights/llama",
		"versions_alive": 4, "versions_tombstoned": 1, "versions_untagged": 2,
		"versions_expiring": 2, "versions_earliest_expires_at": versionExpiryTime,
		"expires_at": volumeExpiryTime,
		"tag_count":  1, "tags": []any{map[string]any{
			"name": "prod", "digest": "b3:aaa", "expires_at": tagExpiryTime,
		}},
		"head": map[string]any{"digest": "b3:aaa", "total_size_bytes": 2048, "created_at": volumeTestTime},
	})

	h.Require.NoError(h.Execute("volume", "stat", "bdn:weights/llama"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Ref:         bdn:weights/llama")
	h.Require.Contains(out, "4 alive, 1 tombstoned, 2 untagged")
	h.Require.Contains(out, "Head size:   2.0 KiB")
	h.Require.Contains(out, "Expires:     "+volumeExpiryTime.Format(time.RFC3339))
	h.Require.Contains(out, "Version expiry: 2 scheduled, earliest "+versionExpiryTime.Format(time.RFC3339))
	h.Require.Contains(out, "prod (expires "+tagExpiryTime.Format(time.RFC3339)+")")
}

func Test_Volume_Stat_Volume_JSONExpiration(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/volumes/weights/llama", 200, map[string]any{
		"name": "llama", "namespace": "weights", "sequence": 7,
		"updated_at": volumeTestTime, "version_ref": "bdn:weights/llama",
		"expires_at":     volumeExpiryTime,
		"versions_alive": 4, "versions_tombstoned": 1, "versions_untagged": 2,
		"versions_expiring": 2, "versions_earliest_expires_at": versionExpiryTime,
		"tag_count": 1, "tags": []any{map[string]any{
			"name": "prod", "digest": "b3:aaa", "expires_at": tagExpiryTime,
		}},
		"head": map[string]any{"digest": "b3:aaa", "total_size_bytes": 2048, "created_at": volumeTestTime},
	})

	h.Require.NoError(h.Execute("volume", "stat", "bdn:weights/llama", "--output", "json"))
	out := h.Stdout.String()
	h.Require.Contains(out, `"expires_at": "`+volumeExpiryTime.Format(time.RFC3339)+`"`)
	h.Require.Contains(out, `"versions_expiring": 2`)
	h.Require.Contains(out, `"versions_earliest_expires_at": "`+versionExpiryTime.Format(time.RFC3339)+`"`)
	h.Require.Contains(out, `"expires_at": "`+tagExpiryTime.Format(time.RFC3339)+`"`)
}

func Test_Volume_Stat_Volume_NoExpiration(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/volumes/weights/llama", 200, map[string]any{
		"name": "llama", "namespace": "weights", "sequence": 7,
		"updated_at": volumeTestTime, "version_ref": "bdn:weights/llama",
		"expires_at":     nil,
		"versions_alive": 1, "versions_tombstoned": 0, "versions_untagged": 0,
		"versions_expiring": 0, "versions_earliest_expires_at": nil,
		"tag_count": 1, "tags": []any{map[string]any{
			"name": "prod", "digest": "b3:aaa", "expires_at": nil,
		}},
		"head": map[string]any{"digest": "b3:aaa", "total_size_bytes": 2048, "created_at": volumeTestTime},
	})

	h.Require.NoError(h.Execute("volume", "stat", "bdn:weights/llama"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Expires:     -")
	h.Require.Contains(out, "Version expiry: -")
	h.Require.Contains(out, "Tags:        prod")
	h.Require.NotContains(out, "prod (expires")
}

func Test_Volume_Stat_Version_Tag(t *testing.T) {
	h := NewCommandHarness(t)
	// The tag rides in the path segment as the selector syntax upstream takes.
	h.MockManagementAPI().SetRoute("GET", "/v1/volumes/weights/llama/versions/:prod", 200,
		volumeVersionPayload)

	h.Require.NoError(h.Execute("volume", "stat", "bdn:weights/llama:prod"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Digest:           b3:aaa")
	h.Require.Contains(out, "Entries:          3")
	h.Require.Contains(out, "Expires:          "+versionExpiryTime.Format(time.RFC3339))
	h.Require.Contains(out, "Volume sequence:  9")
}

func Test_Volume_Stat_Version_TombstoneTimes(t *testing.T) {
	h := NewCommandHarness(t)
	deleteAfter := volumeTestTime.Add(7 * 24 * time.Hour)
	payload := map[string]any{
		"namespace": "weights", "volume": "llama", "digest": "b3:aaa",
		"version_ref": "bdn:weights/llama@aaa", "sequence": 9, "entry_count": 3,
		"total_size_bytes": 2048, "lifecycle": "TOMBSTONED", "is_head": false,
		"tags": []string{}, "created_at": volumeTestTime, "volume_sequence": 10,
		"expires_at": nil, "tombstoned_at": versionExpiryTime, "delete_after": deleteAfter,
	}
	h.MockManagementAPI().SetRoute("GET", "/v1/volumes/weights/llama/versions/@b3:aabbccddeeff", 200, payload)

	h.Require.NoError(h.Execute("volume", "stat", "bdn:weights/llama@b3:aabbccddeeff"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Tombstoned:       "+versionExpiryTime.Format(time.RFC3339))
	h.Require.Contains(out, "Restorable until: "+deleteAfter.Format(time.RFC3339))
}

func Test_Volume_Stat_Version_NoExpiration(t *testing.T) {
	h := NewCommandHarness(t)
	payload := map[string]any{
		"namespace": "weights", "volume": "llama", "digest": "b3:aaa",
		"version_ref": "bdn:weights/llama@aaa", "sequence": 9, "entry_count": 3,
		"total_size_bytes": 2048, "lifecycle": "ALIVE", "is_head": true,
		"tags": []string{"prod"}, "created_at": volumeTestTime, "volume_sequence": 9,
		"expires_at": nil, "tombstoned_at": nil, "delete_after": nil,
	}
	h.MockManagementAPI().SetRoute("GET", "/v1/volumes/weights/llama/versions/@b3:aabbccddeeff", 200, payload)

	h.Require.NoError(h.Execute("volume", "stat", "bdn:weights/llama@b3:aabbccddeeff"))
	h.Require.Contains(h.Stdout.String(), "Expires:          -")
}

func Test_Volume_Stat_Version_Digest(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/volumes/weights/llama/versions/@b3:aabbccddeeff", 200,
		volumeVersionPayload)

	h.Require.NoError(h.Execute("volume", "stat", "bdn:weights/llama@b3:aabbccddeeff"))
	h.Require.Contains(h.Stdout.String(), "Lifecycle:        ALIVE")
}

func Test_Volume_Stat_Version_NoSelector(t *testing.T) {
	// A volume ref with no selector describes the volume, so the version
	// route is only reached through the reserved head lookup, which is what a
	// tagless version ref cannot be. Covered here via a digest-free path.
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/volumes/weights/llama/versions/:head", 200,
		volumeVersionPayload)

	h.Require.NoError(h.Execute("volume", "stat", "bdn:weights/llama:head"))
	h.Require.Contains(h.Stdout.String(), "Digest:           b3:aaa")
}

func Test_Volume_Stat_Version_ShortensRef(t *testing.T) {
	// Every other fixture carries a digest that is already a prefix, which is
	// left alone, so the shortening only shows on a whole one.
	const digest = "b3:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/volumes/weights/llama/versions/@"+digest, 200,
		map[string]any{
			"namespace": "weights", "volume": "llama", "digest": digest,
			"version_ref": "bdn:weights/llama@" + digest, "sequence": 9, "entry_count": 3,
			"total_size_bytes": 2048, "lifecycle": "ALIVE", "is_head": true,
			"tags": []string{"prod"}, "created_at": volumeTestTime, "volume_sequence": 9,
		})

	h.Require.NoError(h.Execute("volume", "stat", "bdn:weights/llama@"+digest))
	out := h.Stdout.String()
	h.Require.Contains(out, "Ref:              bdn:weights/llama@0123456789ab\n")
	// The digest a command writes on its own stays whole, so the output still
	// carries the canonical value the shortened ref abbreviates.
	h.Require.Contains(out, "Digest:           "+digest+"\n")
}

func Test_Volume_Stat_Version_FullRef(t *testing.T) {
	const digest = "b3:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("GET", "/v1/volumes/weights/llama/versions/@"+digest, 200,
		map[string]any{
			"namespace": "weights", "volume": "llama", "digest": digest,
			"version_ref": "bdn:weights/llama@" + digest, "lifecycle": "ALIVE",
			"tags": []string{"prod"}, "created_at": volumeTestTime, "volume_sequence": 9,
		})

	h.Require.NoError(h.Execute("volume", "stat", "--full-ref", "bdn:weights/llama@"+digest))
	h.Require.Contains(h.Stdout.String(), "Ref:              bdn:weights/llama@"+digest+"\n")
}

func Test_Volume_Stat_Entry_File(t *testing.T) {
	h := NewCommandHarness(t)
	withVolumeTransfer(t, h)

	h.Require.NoError(h.Execute("volume", "stat", "bdn:weights/llama/config/run.sh"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Ref:         bdn:weights/llama@b3:a1b2c3d4e5f6/config/run.sh")
	h.Require.Contains(out, "Kind:        file")
	h.Require.Contains(out, "Size:        91 B")
	h.Require.Contains(out, "Mode:        rwsr-xr-x (4755)")
}

func Test_Volume_Stat_Entry_ImpliedDirectory(t *testing.T) {
	// Nothing describes /config/legacy, but a file lives under it, so the
	// path is a directory the version implies rather than records.
	h := NewCommandHarness(t)
	withVolumeTransfer(t, h)

	h.Require.NoError(h.Execute("volume", "stat", "bdn:weights/llama/config/legacy"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Kind:        directory")
	h.Require.NotContains(out, "Mode:")
}

func Test_Volume_Stat_Entry_Missing(t *testing.T) {
	h := NewCommandHarness(t)
	withVolumeTransfer(t, h)

	err := h.Execute("volume", "stat", "bdn:weights/llama/nope.json")
	h.Require.ErrorContains(err, "has no entry at /nope.json")
}

func Test_Volume_Versions_Rows(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/volumes/weights/llama/versions", 200, map[string]any{
		"volume_sequence": 9,
		"versions": []any{
			map[string]any{
				"namespace": "weights", "volume": "llama", "digest": "b3:aaa",
				"version_ref": "bdn:weights/llama@aaa", "sequence": 9,
				"total_size_bytes": 2048, "lifecycle": "ALIVE", "is_head": true,
				"tags": []string{"prod"}, "created_at": volumeTestTime,
				"expires_at": versionExpiryTime, "tombstoned_at": nil, "delete_after": nil,
			},
			map[string]any{
				"namespace": "weights", "volume": "llama", "digest": "b3:bbb",
				"version_ref": "bdn:weights/llama@bbb", "sequence": nil,
				"total_size_bytes": nil, "lifecycle": "TOMBSTONED", "is_head": false,
				"tags": []string{}, "created_at": volumeTestTime,
				"expires_at": nil, "tombstoned_at": versionExpiryTime,
				"delete_after": volumeExpiryTime,
			},
			map[string]any{
				"namespace": "weights", "volume": "llama", "digest": "b3:ccc",
				"version_ref": "bdn:weights/llama@ccc", "sequence": 10,
				"total_size_bytes": 1, "lifecycle": "ALIVE", "is_head": false,
				"tags": []string{"dev"}, "created_at": volumeTestTime,
				"expires_at": nil, "tombstoned_at": nil, "delete_after": nil,
			},
		},
	})

	h.Require.NoError(h.Execute("volume", "versions", "bdn:weights/llama"))
	out := h.Stdout.String()
	h.Require.Contains(out, "LIFECYCLE")
	h.Require.Contains(out, "EXPIRES")
	h.Require.Contains(out, "TOMBSTONED")
	h.Require.Contains(out, "prod")
	h.Require.Contains(out, versionExpiryTime.Format(time.RFC3339))
	h.Require.Regexp(`10\s+b3:ccc\s+1 B\s+ALIVE\s+dev\s+-\s+2026-09-08T17:04:05Z`, out)
	// A version committed before the service recorded a sequence or a size
	// renders as absent rather than as zero.
	h.Require.Regexp(`-\s+b3:bbb\s+-\s+TOMBSTONED`, out)
	h.Require.Equal("false",
		m.FindCall("GET", "/v1/volumes/weights/llama/versions").Query().Get("include_tombstoned"))
}

func Test_Volume_Versions_IncludeTombstoned(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("GET", "/v1/volumes/weights/llama/versions", 200, map[string]any{
		"volume_sequence": 9, "versions": []any{},
	})

	h.Require.NoError(h.Execute("volume", "versions", "bdn:weights/llama", "--include-tombstoned"))
	h.Require.Equal("true",
		m.FindCall("GET", "/v1/volumes/weights/llama/versions").Query().Get("include_tombstoned"))
	h.Require.Contains(h.Stderr.String(), "No volume versions found.")
}

func Test_Volume_Versions_WrongLevel(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("volume", "versions", "bdn:weights/llama:prod")
	h.Require.ErrorContains(err, "names one point in a volume's history rather than the volume")
}

func Test_Volume_Rm_Version(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("DELETE", "/v1/volumes/weights/llama/versions/@b3:aabbccddeeff", 200, map[string]any{
		"namespace": "weights", "volume": "llama", "digest": "b3:aabbccddeeff",
		"version_ref": "bdn:weights/llama@b3:aabbccddeeff", "lifecycle": "TOMBSTONED",
		"delete_after": volumeTestTime, "volume_sequence": 10,
	})

	h.Require.NoError(h.Execute("volume", "rm", "--yes", "bdn:weights/llama@b3:aabbccddeeff"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Lifecycle:        TOMBSTONED")
	h.Require.Contains(out, "Restorable until: 2026-09-08T17:04:05Z")
	// No compare-and-swap unless one is asked for, which no flag does.
	h.Require.Equal("{}",
		strings.TrimSpace(m.FindCall("DELETE", "/v1/volumes/weights/llama/versions/@b3:aabbccddeeff").Body))
}

func Test_Volume_Rm_Volume_Recursive(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("DELETE", "/v1/volumes/weights/llama", 200, map[string]any{
		"namespace": "weights", "name": "llama", "versions_deleted": 4, "volume_sequence": 11,
	})

	h.Require.NoError(h.Execute("volume", "rm", "--recursive", "--yes", "bdn:weights/llama"))
	h.Require.Contains(h.Stdout.String(), "Versions deleted: 4")
}

func Test_Volume_Rm_Volume_RequiresRecursive(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("volume", "rm", "--yes", "bdn:weights/llama")
	h.Require.ErrorContains(err, "pass --recursive")
}

func Test_Volume_Rm_Tag(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("volume", "rm", "--yes", "bdn:weights/llama:prod")
	h.Require.ErrorContains(err, "name that version by digest")
	h.Require.ErrorContains(err, "'baseten volume tag delete --volume-ref bdn:weights/llama --tag prod'")
}

func Test_Volume_Rm_Path(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("volume", "rm", "--yes", "bdn:weights/llama/config/model.json")
	h.Require.ErrorContains(err, "a version's contents are immutable")
}

func Test_Volume_Rm_RequiresYesOffTerminal(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("volume", "rm", "bdn:weights/llama@b3:aabbccddeeff")
	h.Require.ErrorContains(err, "pass --yes")
}

func Test_Volume_Restore_Version(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute(
		"POST", "/v1/volumes/weights/llama/versions/@b3:aabbccddeeff/restore", 200, map[string]any{
			"namespace": "weights", "volume": "llama", "digest": "b3:aabbccddeeff",
			"version_ref": "bdn:weights/llama@b3:aabbccddeeff", "lifecycle": "ALIVE",
			"volume_sequence": 12,
		})

	h.Require.NoError(h.Execute("volume", "restore", "bdn:weights/llama@b3:aabbccddeeff"))
	h.Require.Contains(h.Stdout.String(), "Lifecycle: ALIVE")
}

func Test_Volume_Restore_RequiresDigest(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("volume", "restore", "bdn:weights/llama:prod")
	h.Require.ErrorContains(err, "does not name a deleted version")
}

const volumeUpdatePath = "/v1/volumes/weights/llama"

// volumeUpdatePayload is a volume update response with no expiration time.
var volumeUpdatePayload = map[string]any{
	"namespace": "weights", "volume": "llama", "expires_at": nil, "volume_sequence": 12,
}

func Test_Volume_Update_SetsExpiration(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("PATCH", volumeUpdatePath, 200, map[string]any{
		"namespace": "weights", "volume": "llama", "expires_at": volumeExpiryTime, "volume_sequence": 12,
	})

	h.Require.NoError(h.Execute("volume", "update", "bdn:weights/llama",
		"--expires-at", "2026-09-11T17:04:05Z", "--yes"))
	h.Require.Equal(`{"expires_at":"2026-09-11T17:04:05Z"}`,
		strings.TrimSpace(m.FindCall("PATCH", volumeUpdatePath).Body))
	out := h.Stdout.String()
	h.Require.Contains(out, "Namespace:       weights\n")
	h.Require.Contains(out, "Volume:          llama\n")
	h.Require.Contains(out, "Expires:         2026-09-11T17:04:05Z\n")
	h.Require.Contains(out, "Volume sequence: 12\n")
}

func Test_Volume_Update_ClearSendsNull(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("PATCH", volumeUpdatePath, 200, volumeUpdatePayload)

	h.Require.NoError(h.Execute("volume", "update", "bdn:weights/llama", "--clear-expires-at", "--yes"))
	// A clear sends an explicit null. An omitted field would be the API's 400.
	h.Require.Equal(`{"expires_at":null}`, strings.TrimSpace(m.FindCall("PATCH", volumeUpdatePath).Body))
	h.Require.Contains(h.Stdout.String(), "Expires:         -\n")
}

func Test_Volume_Update_BadExpiresAt(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	// No --yes, so a "pass --yes" error would mean the prompt came before
	// the check.
	err := h.Execute("volume", "update", "bdn:weights/llama", "--expires-at", "2030-01-01T00:00:00")
	h.Require.ErrorContains(err, "must be an RFC 3339 date-time")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Update_PastExpiresAtReachesTheAPI(t *testing.T) {
	// The future bound is the management API's, so a past time is sent and
	// its 400 is the error.
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("PATCH", volumeUpdatePath, 400, map[string]any{
		"code": "VALIDATION_ERROR", "message": "expires_at must be after the request time",
	})

	err := h.Execute("volume", "update", "bdn:weights/llama", "--expires-at", "2020-01-01T00:00:00Z", "--yes")
	h.Require.ErrorContains(err, "expires_at must be after the request time")
	h.Require.Equal(int(public.ExitValidation), h.ExitCode)
	h.Require.Len(m.Calls(), 1)
	h.Require.Equal("2020-01-01T00:00:00Z", m.Calls()[0].BodyJSON(t)["expires_at"])
}

func Test_Volume_Update_RequiresOneFlag(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "update", "bdn:weights/llama", "--yes")
	h.Require.ErrorContains(err, "at least one of the flags in the group")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Update_RejectsBothFlags(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "update", "bdn:weights/llama",
		"--expires-at", "2030-01-01T00:00:00Z", "--clear-expires-at", "--yes")
	h.Require.ErrorContains(err, "none of the others can be")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Update_RequiresYesOffTerminal(t *testing.T) {
	for _, args := range [][]string{
		{"--expires-at", "2030-01-01T00:00:00Z"},
		{"--clear-expires-at"},
	} {
		t.Run(args[0], func(t *testing.T) {
			h := NewCommandHarness(t)
			m := h.MockManagementAPI()

			err := h.Execute(append([]string{"volume", "update", "bdn:weights/llama"}, args...)...)
			h.Require.ErrorContains(err, "pass --yes")
			h.Require.Equal(int(public.ExitUsage), h.ExitCode)
			h.Require.Empty(m.Calls())
		})
	}
}

func Test_Volume_Update_Namespace(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "update", "bdn:weights", "--clear-expires-at", "--yes")
	h.Require.ErrorContains(err, "ref bdn:weights/ names a namespace, and an expiration time belongs to a volume")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Update_Selector(t *testing.T) {
	for _, selector := range []string{":prod", "@b3:aabbccddeeff"} {
		t.Run(selector, func(t *testing.T) {
			h := NewCommandHarness(t)
			m := h.MockManagementAPI()

			err := h.Execute("volume", "update", "bdn:weights/llama"+selector, "--clear-expires-at", "--yes")
			h.Require.ErrorContains(err, "names a version, and an expiration time belongs to the whole volume")
			h.Require.Equal(int(public.ExitUsage), h.ExitCode)
			h.Require.Empty(m.Calls())
		})
	}
}

func Test_Volume_Update_Path(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "update", "bdn:weights/llama/config", "--clear-expires-at", "--yes")
	h.Require.ErrorContains(err, "names a path, and an expiration time belongs to the whole volume")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Update_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("PATCH", volumeUpdatePath, 200, map[string]any{
		"namespace": "weights", "volume": "llama", "expires_at": volumeExpiryTime, "volume_sequence": 12,
	})

	h.Require.NoError(h.Execute("volume", "update", "bdn:weights/llama",
		"--expires-at", "2026-09-11T17:04:05Z", "--yes", "--output", "json"))
	out := h.Stdout.String()
	h.Require.Contains(out, `"expires_at": "2026-09-11T17:04:05Z"`)
	h.Require.Contains(out, `"volume_sequence": 12`)
}

func Test_Volume_Update_Conflict(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("PATCH", volumeUpdatePath, 409, map[string]any{
		"code": "CONFLICT", "message": "volume changed",
		"details": map[string]any{"reason": "CAS_CONFLICT", "domain": "bdn.baseten.co"},
	})

	err := h.Execute("volume", "update", "bdn:weights/llama", "--clear-expires-at", "--yes", "--output", "json")
	h.Require.ErrorContains(err, "volume changed")
	h.Require.Equal(int(public.ExitValidation), h.ExitCode)
	// Nothing retries, so the conflict reaches the caller with its code.
	h.Require.Len(m.Calls(), 1)
	jsonErr := decodeJSONErrorEnvelope(h)
	h.Require.Equal(409, jsonErr.APIStatusCode)
	h.Require.Equal("CONFLICT", jsonErr.APIErrorCode)
	h.Require.Equal("CAS_CONFLICT", jsonErr.APIDetails["reason"])
}

func Test_Volume_Update_NotFound(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("PATCH", volumeUpdatePath, 404, map[string]any{
		"code": "NOT_FOUND", "message": "volume not found",
	})

	err := h.Execute("volume", "update", "bdn:weights/llama", "--clear-expires-at", "--yes")
	h.Require.ErrorContains(err, "volume not found")
	h.Require.Equal(int(public.ExitNotFound), h.ExitCode)
	h.Require.Len(m.Calls(), 1)
}

func Test_Volume_Update_MissingRef(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "update", "--clear-expires-at", "--yes")
	h.Require.ErrorContains(err, "accepts 1 arg")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Update_RejectsSecondRef(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "update", "bdn:weights/llama", "--clear-expires-at", "--yes", "bdn:weights/other")
	h.Require.ErrorContains(err, "accepts 1 arg")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Cat_File(t *testing.T) {
	h := NewCommandHarness(t)
	fake := withVolumeTransfer(t, h)
	fake.Contents = map[string]string{"/config/model.json": `{"hidden_size":4096}`}

	h.Require.NoError(h.Execute("volume", "cat", "bdn:weights/llama/config/model.json"))
	// Exactly the bytes, with nothing added, so it can be redirected.
	h.Require.Equal(`{"hidden_size":4096}`, h.Stdout.String())
	// A handler replaces the destination directory, which is what makes this
	// a pipe rather than a download.
	h.Require.Empty(fake.PullOptions.DestDir)
	h.Require.Equal(client.VolumeConcurrencyOptions{}, fake.PullOptions.Concurrency)
}

func Test_Volume_Cat_Concurrency(t *testing.T) {
	h := NewCommandHarness(t)
	fake := withVolumeTransfer(t, h)
	fake.Contents = map[string]string{"/config/model.json": `{"hidden_size":4096}`}

	h.Require.NoError(h.Execute("volume", "cat", "bdn:weights/llama/config/model.json",
		"--chunk-operations", "8", "--max-in-flight-mib", "512"))

	h.Require.Equal(client.VolumeConcurrencyOptions{
		ChunkOperations:  8,
		MaxBytesInFlight: 512 * 1024 * 1024,
	}, fake.PullOptions.Concurrency)
	h.Require.Equal(`{"hidden_size":4096}`, h.Stdout.String())
	h.Require.Empty(h.Stderr.String())
}

func Test_Volume_Cat_Directory(t *testing.T) {
	h := NewCommandHarness(t)
	withVolumeTransfer(t, h)

	err := h.Execute("volume", "cat", "bdn:weights/llama/config/tokenizer")
	h.Require.ErrorContains(err, "is a directory, and only a file has bytes to write")
	h.Require.Empty(h.Stdout.String())
}

func Test_Volume_Cat_ImpliedDirectory(t *testing.T) {
	// Nothing describes /config/legacy, so the first entry delivered is the
	// file beneath it, which the path check catches rather than writing.
	h := NewCommandHarness(t)
	withVolumeTransfer(t, h)

	err := h.Execute("volume", "cat", "bdn:weights/llama/config/legacy")
	h.Require.ErrorContains(err, "names a directory, which holds /config/legacy/old.json")
}

func Test_Volume_Cat_NoPath(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("volume", "cat", "bdn:weights/llama")
	h.Require.ErrorContains(err, "names no file to write")
}

func Test_Volume_Cat_RejectsJSON(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("volume", "cat", "bdn:weights/llama/config/model.json", "--output", "json")
	h.Require.ErrorContains(err, "writes a file's bytes, which have no JSON form")
}

func Test_Volume_Push(t *testing.T) {
	h := NewCommandHarness(t)
	now := volumeTestTime
	h.Context = cmd.WithNow(h.Context, func() time.Time { result := now; now = now.Add(1500 * time.Millisecond); return result })
	fake := withVolumeTransfer(t, h)
	fake.PushResult = &client.PushVolumeResult{
		VersionRef: client.VolumeRef{
			Namespace: "weights", Volume: "llama", Digest: "b3:a1b2c3d4e5f6",
		},
		Sequence: 13, HeadUpdated: true, TagsApplied: []string{"prod"},
		Files: 3, Bytes: 4096, Chunks: 9, Unique: 4, Reused: 3, Existing: 2,
	}
	dir := t.TempDir()

	h.Require.NoError(h.Execute("volume", "push", dir, "bdn:weights/llama",
		"--tag", "prod", "--source-uri", "hf://meta/llama@main",
		"--file-jobs", "4", "--chunk-operations", "8", "--max-in-flight-mib", "512"))

	opts := fake.PushOptions
	h.Require.Equal(dir, opts.SourceDir)
	h.Require.Equal("bdn:weights/llama", opts.Ref.String())
	h.Require.Equal([]string{"prod"}, opts.Tags)
	h.Require.Equal("hf://meta/llama@main", opts.SourceURI)
	h.Require.Equal(4, opts.Concurrency.FileJobs)
	h.Require.Equal(8, opts.Concurrency.ChunkOperations)
	h.Require.Equal(int64(512*1024*1024), opts.Concurrency.MaxBytesInFlight)

	out := h.Stdout.String()
	h.Require.Contains(out, "Ref:      bdn:weights/llama@b3:a1b2c3d4e5f6")
	h.Require.Contains(out, "Digest:   b3:a1b2c3d4e5f6")
	h.Require.Contains(out, "Contents: 3 files, 4.0 KiB")
	h.Require.Contains(out, "Uploaded: 4 of 9 chunks")
	h.Require.Contains(out, "Tags:     prod")
	h.Require.Contains(h.Stdout.String(), "1.5s")
}

func Test_Volume_Push_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	now := volumeTestTime
	h.Context = cmd.WithNow(h.Context, func() time.Time { result := now; now = now.Add(1500 * time.Millisecond); return result })
	fake := withVolumeTransfer(t, h)
	fake.PushResult = &client.PushVolumeResult{
		VersionRef: client.VolumeRef{Namespace: "weights", Volume: "llama", Digest: "b3:a1b2"},
		Chunks:     9, Unique: 4, Reused: 3, Existing: 2, HeadMoveDenied: true,
	}

	h.Require.NoError(h.Execute("volume", "push", t.TempDir(), "bdn:weights/llama",
		"--output", "json"))
	out := h.Stdout.String()
	// The four-way chunk partition, rather than a lossy uploaded/reused split.
	h.Require.Contains(out, `"chunks": 9`)
	h.Require.Contains(out, `"chunks_unique": 4`)
	h.Require.Contains(out, `"chunks_reused": 3`)
	h.Require.Contains(out, `"chunks_existing": 2`)
	h.Require.Contains(out, `"head_move_denied": true`)
	h.Require.Contains(h.Stderr.String(), "could not move head")
	h.Require.Contains(h.Stdout.String(), `"duration_seconds": 1.5`)
}

func Test_Volume_Push_RefTag(t *testing.T) {
	// A tag on the ref is taken off and applied to what the push publishes,
	// which is what --tag does, so the volume itself is what gets pushed to.
	h := NewCommandHarness(t)
	fake := withVolumeTransfer(t, h)

	h.Require.NoError(h.Execute("volume", "push", t.TempDir(), "bdn:weights/llama:prod"))
	h.Require.Equal("bdn:weights/llama", fake.PushOptions.Ref.String())
	h.Require.Equal([]string{"prod"}, fake.PushOptions.Tags)
}

func Test_Volume_Push_RefTagAndFlag(t *testing.T) {
	// Both spellings write, so naming a tag each way applies two tags rather
	// than one of them winning.
	h := NewCommandHarness(t)
	fake := withVolumeTransfer(t, h)

	h.Require.NoError(h.Execute("volume", "push", t.TempDir(), "bdn:weights/llama:prod",
		"--tag", "v2", "--tag", "latest"))
	h.Require.Equal("bdn:weights/llama", fake.PushOptions.Ref.String())
	h.Require.Equal([]string{"v2", "latest", "prod"}, fake.PushOptions.Tags)
}

func Test_Volume_Push_RefSelectsAVersion(t *testing.T) {
	h := NewCommandHarness(t)
	withVolumeTransfer(t, h)

	// A digest names a version that already exists, which a push cannot
	// publish onto, and a path names less than a whole tree.
	err := h.Execute("volume", "push", t.TempDir(), "bdn:weights/llama@b3:a1b2c3d4e5f6")
	h.Require.ErrorContains(err, "names a point")
	err = h.Execute("volume", "push", t.TempDir(), "bdn:weights/llama:prod/config")
	h.Require.ErrorContains(err, "names a path")
}

func Test_Volume_Pull(t *testing.T) {
	h := NewCommandHarness(t)
	now := volumeTestTime
	h.Context = cmd.WithNow(h.Context, func() time.Time { result := now; now = now.Add(1500 * time.Millisecond); return result })
	fake := withVolumeTransfer(t, h)
	fake.PullResult = &client.PullVolumeResult{
		VersionRef: client.VolumeRef{Namespace: "weights", Volume: "llama", Digest: "b3:a1b2"},
		Files:      2, Bytes: 2048, SelectedFiles: 2, TotalFiles: 7,
		ChunksFetched: 5, ChunksReused: 1,
	}
	dir := t.TempDir()

	h.Require.NoError(h.Execute("volume", "pull", "bdn:weights/llama:prod/config", dir,
		"--strip-prefix", "--include", "tokenizer", "--overwrite"))

	opts := fake.PullOptions
	h.Require.Equal(dir, opts.DestDir)
	h.Require.Equal("/config", opts.Ref.Path)
	h.Require.Equal("prod", opts.Ref.Tag)
	h.Require.True(opts.StripRefPath)
	h.Require.True(opts.Overwrite)
	h.Require.Equal([]string{"tokenizer"}, opts.Include)

	out := h.Stdout.String()
	h.Require.Contains(out, "Written:     2 files, 2.0 KiB")
	h.Require.Contains(out, "Selected:    2 of 7 files")
	h.Require.Contains(h.Stdout.String(), "1.5s")
}

func Test_Volume_Pull_Namespace(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("volume", "pull", "bdn:weights", t.TempDir())
	h.Require.ErrorContains(err, "names a namespace, and there is no tree to download")
}

func Test_Volume_Pull_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	now := volumeTestTime
	h.Context = cmd.WithNow(h.Context, func() time.Time { result := now; now = now.Add(1500 * time.Millisecond); return result })
	fake := withVolumeTransfer(t, h)
	fake.PullResult = &client.PullVolumeResult{
		VersionRef: client.VolumeRef{Namespace: "weights", Volume: "llama", Digest: "b3:a1b2"},
		Files:      2, Bytes: 2048, SelectedFiles: 2, TotalFiles: 2,
		Warnings: []client.VolumeWarning{{
			Path: "/config/current", Kind: client.VolumeWarningKindDanglingLink, Detail: "points outside",
		}},
	}
	dir := t.TempDir()

	h.Require.NoError(h.Execute("volume", "pull", "bdn:weights/llama", dir, "--output", "json"))
	out := h.Stdout.String()
	h.Require.Contains(out, `"version_ref": "bdn:weights/llama@b3:a1b2"`)
	h.Require.Contains(out, fmt.Sprintf(`"dest_dir": %q`, dir))
	// Containment findings describe what was written, so they are reported
	// rather than swallowed.
	h.Require.Contains(out, "/config/current")
	h.Require.Contains(h.Stdout.String(), `"duration_seconds": 1.5`)
}

// Exercise progress through command invocation so callback wiring and cleanup
// are covered along with the displayed counters.
func Test_Volume_ProgressFinalCounters(t *testing.T) {
	for _, action := range []string{"push", "pull"} {
		for _, outcome := range []string{"phase-change", "return", "error"} {
			t.Run(action+"/"+outcome, func(t *testing.T) {
				h := NewCommandHarness(t)
				fake := withVolumeTransfer(t, h)
				phase, next := client.VolumePhaseUpload, client.VolumePhaseCommit
				if action == "pull" {
					phase, next = client.VolumePhaseDownload, client.VolumePhasePublish
				}
				fake.OnProgress = func(progress func(client.VolumeProgress)) error {
					p := client.VolumeProgress{Phase: phase, TotalFiles: 2, TotalBytes: 73}
					progress(p)
					p.Files, p.Bytes = 1, 30
					progress(p)
					p.Files, p.Bytes = 2, 73
					progress(p)
					progress(p) // Identical callbacks must not duplicate output.
					if outcome == "phase-change" {
						progress(client.VolumeProgress{Phase: next})
					}
					if outcome == "error" {
						return errors.New("transfer failed")
					}
					return nil
				}
				args := []string{"volume", action, t.TempDir(), "bdn:weights/llama"}
				if action == "pull" {
					args[2], args[3] = args[3], args[2]
				}
				err := h.Execute(args...)
				if outcome == "error" {
					h.Require.ErrorContains(err, "transfer failed")
				} else {
					h.Require.NoError(err)
				}
				output := h.Stderr.String()
				final := fmt.Sprintf("  %s: 2/2 files, 73 B/73 B, 0 B/s\n", phase)
				h.Require.Equal(1, strings.Count(output, final), output)
				if outcome == "phase-change" {
					h.Require.Contains(output, final+fmt.Sprintf("  %s...\n", next))
				}
			})
		}
	}
}

// A channel lets the fake transfer observe output while the command is still
// running without reading the harness's bytes.Buffer concurrently.
type volumeProgressOutput chan string

func (out volumeProgressOutput) Write(p []byte) (int, error) {
	out <- string(p)
	return len(p), nil
}

func Test_Volume_ProgressWhileTransferIsRunning(t *testing.T) {
	for _, action := range []string{"push", "pull"} {
		t.Run(action, func(t *testing.T) {
			h := NewCommandHarness(t)
			ticks := make(chan time.Time, 1)
			var stopped atomic.Int64
			h.Context = cmd.WithTicker(h.Context, func(interval time.Duration) (<-chan time.Time, func()) {
				h.Require.Equal(2*time.Second, interval)
				return ticks, func() { stopped.Add(1) }
			})
			fake := withVolumeTransfer(t, h)
			output := make(volumeProgressOutput, 32)
			phase := client.VolumePhaseUpload
			if action == "pull" {
				phase = client.VolumePhaseDownload
			}
			fake.OnProgress = func(progress func(client.VolumeProgress)) error {
				p := client.VolumeProgress{Phase: phase, TotalFiles: 4}
				progress(p)
				p.Files = 3
				progress(p)
				ticks <- time.Now() // Flush pending progress without another callback.
				timeout := time.NewTimer(10 * time.Second)
				defer timeout.Stop()
				for {
					select {
					case line := <-output:
						if strings.Contains(line, "3/4 files") {
							p.Files = 4
							progress(p)
							return nil
						}
					case <-timeout.C:
						return errors.New("pending progress was not displayed while the transfer was running")
					}
				}
			}
			args := []string{"volume", action, t.TempDir(), "bdn:weights/llama"}
			if action == "pull" {
				args[2], args[3] = args[3], args[2]
			}
			h.Require.NoError(cmd.Execute(h.Context, cmd.ExecuteOptions{
				Args: args, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: output,
			}))
			h.Require.Equal(int64(1), stopped.Load())
			close(output) // Execute has joined the progress worker.
			var remaining strings.Builder
			for line := range output {
				remaining.WriteString(line)
			}
			h.Require.Equal(1, strings.Count(remaining.String(), "4/4 files"), remaining.String())
			h.Require.NotContains(remaining.String(), "3/4 files")
		})
	}
}

func Test_Volume_ProgressDoesNotCorruptJSON(t *testing.T) {
	for _, action := range []string{"push", "pull"} {
		t.Run(action, func(t *testing.T) {
			h := NewCommandHarness(t)
			var clock atomic.Int64
			h.Context = cmd.WithNow(h.Context, func() time.Time {
				return volumeTestTime.Add(time.Duration(clock.Load()))
			})
			fake := withVolumeTransfer(t, h)
			ref := client.VolumeRef{Namespace: "weights", Volume: "llama", Digest: "b3:a1b2"}
			fake.PushResult = &client.PushVolumeResult{VersionRef: ref, Files: 2, Bytes: 73}
			fake.PullResult = &client.PullVolumeResult{VersionRef: ref, Files: 2, Bytes: 73}
			phase, next := client.VolumePhaseUpload, client.VolumePhaseCommit
			if action == "pull" {
				phase, next = client.VolumePhaseDownload, client.VolumePhasePublish
			}
			fake.OnProgress = func(progress func(client.VolumeProgress)) error {
				p := client.VolumeProgress{Phase: phase, TotalFiles: 2, TotalBytes: 73}
				progress(p)
				p.Files, p.Bytes = 2, 73
				progress(p)
				clock.Store(int64(1500 * time.Millisecond))
				progress(client.VolumeProgress{Phase: next})
				return nil
			}
			args := []string{"volume", action, t.TempDir(), "bdn:weights/llama", "--output", "json"}
			if action == "pull" {
				args[2], args[3] = args[3], args[2]
			}
			h.Require.NoError(h.Execute(args...))
			var result struct {
				VersionRef string  `json:"version_ref"`
				Files      int64   `json:"files"`
				Bytes      int64   `json:"bytes"`
				Duration   float64 `json:"duration_seconds"`
			}
			// Unmarshal rejects progress text before or after the JSON document.
			h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &result))
			h.Require.Equal(ref.String(), result.VersionRef)
			h.Require.Equal(int64(2), result.Files)
			h.Require.Equal(int64(73), result.Bytes)
			h.Require.Equal(1.5, result.Duration)
			final := fmt.Sprintf("  %s: 2/2 files, 73 B/73 B, 0 B/s\n", phase)
			h.Require.Contains(h.Stderr.String(), final+fmt.Sprintf("  %s...\n", next))
			h.Require.Equal(1, strings.Count(h.Stderr.String(), final))
		})
	}
}

func Test_Volume_Push_ConflictMessage(t *testing.T) {
	for _, format := range []string{"text", "json", "jsonl"} {
		for _, detail := range []string{"conditional put: If-Match failed", "object already exists"} {
			t.Run(format+"/"+detail, func(t *testing.T) {
				h := NewCommandHarness(t)
				fake := withVolumeTransfer(t, h)
				calls := 0
				fake.OnProgress = func(_ func(client.VolumeProgress)) error {
					calls++
					return fmt.Errorf("commit: %w", &client.VolumeError{
						Reason:  client.VolumeErrorReasonCASConflict,
						Message: detail,
						Err:     &managementapi.ResponseError{StatusCode: 409, Body: `{"code":"CAS_CONFLICT","details":{"storage":"internal"}}`},
					})
				}
				err := h.Execute("volume", "push", t.TempDir(), "bdn:weights/llama", "--output", format)
				h.Require.ErrorContains(err, "this volume was updated")
				h.Require.Equal(1, calls)
				h.Require.Equal(1, h.ExitCode)
				h.Require.Contains(h.Stderr.String(), "please push again")
				h.Require.Contains(h.Stderr.String(), "bdn:weights/llama")
				for _, output := range []string{err.Error(), h.Stdout.String(), h.Stderr.String()} {
					h.Require.NotContains(output, "CAS_CONFLICT")
					h.Require.NotContains(output, detail)
					h.Require.NotContains(output, "internal")
				}
				if format == "text" {
					h.Require.Empty(h.Stdout.String())
				} else {
					jsonErr := decodeJSONErrorEnvelope(h)
					h.Require.Contains(jsonErr.Message, "please push again")
					h.Require.Equal("ErrGeneric", jsonErr.Type)
					h.Require.Empty(jsonErr.APIErrorCode)
					h.Require.Empty(jsonErr.APIDetails)
				}
			})
		}
	}
}

func Test_Volume_Push_OtherErrorsPreserved(t *testing.T) {
	for _, original := range []error{
		&client.VolumeError{Reason: client.VolumeErrorReasonPermissionDenied, Message: "access denied"},
		errors.New("CAS_CONFLICT in an unrelated error"),
	} {
		t.Run(original.Error(), func(t *testing.T) {
			h := NewCommandHarness(t)
			fake := withVolumeTransfer(t, h)
			fake.OnProgress = func(_ func(client.VolumeProgress)) error { return original }
			err := h.Execute("volume", "push", t.TempDir(), "bdn:weights/llama")
			h.Require.ErrorContains(err, original.Error())
			h.Require.Contains(h.Stderr.String(), original.Error())
		})
	}
}

func Test_Volume_FlagGuidance(t *testing.T) {
	for _, format := range []string{"text", "json", "jsonl"} {
		for _, tc := range []struct {
			name     string
			args     []string
			want     string
			internal string
		}{
			{"head flag", []string{"push", ".", "bdn:weights/llama", "--tag", "head"}, "omit --tag head or :head", "RequireHeadMove"},
			{"head ref", []string{"push", ".", "bdn:weights/llama:head"}, "omit --tag head or :head", "RequireHeadMove"},
			{"strip without path", []string{"pull", "bdn:weights/llama", ".", "--strip-prefix"}, "--strip-prefix requires a path", "StripRefPath"},
			{"strip root", []string{"pull", "bdn:weights/llama/", ".", "--strip-prefix"}, "--strip-prefix requires a path", "StripRefPath"},
		} {
			t.Run(format+"/"+tc.name, func(t *testing.T) {
				h := NewCommandHarness(t)
				fake := withVolumeTransfer(t, h)
				fake.OnProgress = func(_ func(client.VolumeProgress)) error {
					t.Fatal("invalid flags must be rejected before transfer")
					return nil
				}
				args := append([]string{"volume"}, tc.args...)
				err := h.Execute(append(args, "--output", format)...)
				h.Require.ErrorContains(err, tc.want)
				h.Require.NotContains(err.Error(), tc.internal)
				if format != "text" {
					out := decodeJSONErrorEnvelope(h)
					h.Require.Equal("ErrUsage", out.Type)
					h.Require.Contains(out.Message, tc.want)
					h.Require.NotContains(out.Message, tc.internal)
				}
			})
		}
	}
}

func Test_Volume_Pull_OverwriteGuidance(t *testing.T) {
	for _, format := range []string{"text", "json", "jsonl"} {
		t.Run(format, func(t *testing.T) {
			h := NewCommandHarness(t)
			fake := withVolumeTransfer(t, h)
			fake.OnProgress = func(_ func(client.VolumeProgress)) error {
				return errors.New("destination is not empty; set Overwrite to write into it")
			}
			err := h.Execute("volume", "pull", "bdn:weights/llama", "destination", "--output", format)
			h.Require.ErrorContains(err, "destination is not empty; use --overwrite")
			h.Require.Contains(h.Stderr.String(), "choose an empty directory")
			h.Require.NotContains(h.Stderr.String(), "set Overwrite")
			if format != "text" {
				out := decodeJSONErrorEnvelope(h)
				h.Require.Contains(out.Message, "use --overwrite")
				h.Require.NotContains(out.Message, "set Overwrite")
			}
		})
	}
}

func Test_Volume_Pull_UnrelatedErrorPreserved(t *testing.T) {
	h := NewCommandHarness(t)
	fake := withVolumeTransfer(t, h)
	original := errors.New("cannot open Overwrite: permission denied")
	fake.OnProgress = func(_ func(client.VolumeProgress)) error { return original }
	err := h.Execute("volume", "pull", "bdn:weights/llama", "destination")
	h.Require.ErrorContains(err, original.Error())
	h.Require.Contains(h.Stderr.String(), original.Error())
}

const (
	volumeTagsPath       = "/v1/volumes/weights/llama/tags"
	volumeTagDeletePath  = volumeTagsPath + "/prod"
	volumeTagRefByDigest = "bdn:weights/llama@b3:aabbccddeeff"
)

// volumeTagSetPayload is a tag response with no tag expiration.
var volumeTagSetPayload = map[string]any{
	"namespace": "weights", "volume": "llama", "tag": "prod", "digest": "b3:aabbccddeeff",
	"version_ref": volumeTagRefByDigest, "volume_sequence": 10, "expires_at": nil,
}

// volumeTagDeletePayload is a tag delete as the management API renders it.
var volumeTagDeletePayload = map[string]any{
	"namespace": "weights", "volume": "llama", "tag": "prod", "deleted": true, "volume_sequence": 11,
}

// volumeTagConflictPayload is the 409 the management API answers when the
// volume changed under the request.
var volumeTagConflictPayload = map[string]any{
	"code": "CONFLICT", "message": "volume changed",
	"details": map[string]any{"reason": "CAS_CONFLICT", "domain": "bdn.baseten.co"},
}

func Test_Volume_Tag_Set_ByDigest(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", volumeTagsPath, 200, volumeTagSetPayload)

	h.Require.NoError(h.Execute("volume", "tag", "set", "--volume-ref", volumeTagRefByDigest, "--tag", "prod"))
	// expires_at and expected_sequence are absent unless asked for, and no flag
	// exposes the sequence.
	h.Require.Equal(`{"tag":"prod","version":"@b3:aabbccddeeff"}`,
		strings.TrimSpace(m.FindCall("POST", volumeTagsPath).Body))
	out := h.Stdout.String()
	h.Require.Contains(out, "Ref:             bdn:weights/llama@b3:aabbccddeeff\n")
	h.Require.Contains(out, "Tag:             prod\n")
	h.Require.Contains(out, "Digest:          b3:aabbccddeeff\n")
	h.Require.Contains(out, "Expires:         -\n")
	h.Require.Contains(out, "Volume sequence: 10\n")
}

func Test_Volume_Tag_Set_ByTagSelector(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", volumeTagsPath, 200, volumeTagSetPayload)

	h.Require.NoError(h.Execute("volume", "tag", "set", "--volume-ref", "bdn:weights/llama:canary", "--tag", "prod"))
	h.Require.Equal(":canary", m.FindCall("POST", volumeTagsPath).BodyJSON(t)["version"])
}

func Test_Volume_Tag_Set_ByHead(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", volumeTagsPath, 200, volumeTagSetPayload)

	h.Require.NoError(h.Execute("volume", "tag", "set", "--volume-ref", "bdn:weights/llama", "--tag", "prod"))
	h.Require.Equal("head", m.FindCall("POST", volumeTagsPath).BodyJSON(t)["version"])
}

func Test_Volume_Tag_Set_HeadAsTag(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", volumeTagsPath, 200, map[string]any{
		"namespace": "weights", "volume": "llama", "tag": "head", "digest": "b3:aabbccddeeff",
		"version_ref": volumeTagRefByDigest, "volume_sequence": 10, "expires_at": nil,
	})

	h.Require.NoError(h.Execute("volume", "tag", "set", "--volume-ref", volumeTagRefByDigest, "--tag", "head", "--yes"))
	h.Require.Equal("head", m.FindCall("POST", volumeTagsPath).BodyJSON(t)["tag"])
	h.Require.Contains(h.Stdout.String(), "Tag:             head\n")
}

func Test_Volume_Tag_Set_HeadRequiresYesOffTerminal(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "tag", "set", "--volume-ref", volumeTagRefByDigest, "--tag", "head")
	h.Require.ErrorContains(err, "pass --yes")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Tag_Set_ExpiresAt(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", volumeTagsPath, 200, map[string]any{
		"namespace": "weights", "volume": "llama", "tag": "prod", "digest": "b3:aabbccddeeff",
		"version_ref": volumeTagRefByDigest, "volume_sequence": 10, "expires_at": tagExpiryTime,
	})

	h.Require.NoError(h.Execute("volume", "tag", "set", "--volume-ref", volumeTagRefByDigest, "--tag", "prod",
		"--expires-at", tagExpiryTime.Format(time.RFC3339)))
	h.Require.Equal(`{"expires_at":"2026-09-09T05:04:05Z","tag":"prod","version":"@b3:aabbccddeeff"}`,
		strings.TrimSpace(m.FindCall("POST", volumeTagsPath).Body))
	h.Require.Contains(h.Stdout.String(), "Expires:         2026-09-09T05:04:05Z\n")
}

func Test_Volume_Tag_Set_PastExpiresAtReachesTheAPI(t *testing.T) {
	// The future bound is the management API's, so a past time is sent and
	// its 400 is the error.
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", volumeTagsPath, 400, map[string]any{
		"code": "VALIDATION_ERROR", "message": "expires_at must be after the request time",
	})

	err := h.Execute("volume", "tag", "set", "--volume-ref", volumeTagRefByDigest, "--tag", "prod",
		"--expires-at", "2020-01-01T00:00:00Z")
	h.Require.ErrorContains(err, "expires_at must be after the request time")
	h.Require.Equal(int(public.ExitValidation), h.ExitCode)
	h.Require.Len(m.Calls(), 1)
	h.Require.Equal("2020-01-01T00:00:00Z", m.Calls()[0].BodyJSON(t)["expires_at"])
}

func Test_Volume_Tag_Set_BadExpiresAt(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "tag", "set", "--volume-ref", volumeTagRefByDigest, "--tag", "prod",
		"--expires-at", "2030-01-01T00:00:00")
	h.Require.ErrorContains(err, "must be an RFC 3339 date-time")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Tag_Set_EmptyExpiresAtMeansNoExpiration(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", volumeTagsPath, 200, volumeTagSetPayload)

	h.Require.NoError(h.Execute("volume", "tag", "set", "--volume-ref", volumeTagRefByDigest, "--tag", "prod",
		"--expires-at", ""))
	h.Require.Equal(`{"tag":"prod","version":"@b3:aabbccddeeff"}`,
		strings.TrimSpace(m.FindCall("POST", volumeTagsPath).Body))
}

func Test_Volume_Tag_Set_CaseKept(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", volumeTagsPath, 200, map[string]any{
		"namespace": "weights", "volume": "llama", "tag": "Prod", "digest": "b3:aabbccddeeff",
		"version_ref": volumeTagRefByDigest, "volume_sequence": 10, "expires_at": nil,
	})

	h.Require.NoError(h.Execute("volume", "tag", "set", "--volume-ref", volumeTagRefByDigest, "--tag", "Prod"))
	h.Require.Equal("Prod", m.FindCall("POST", volumeTagsPath).BodyJSON(t)["tag"])
}

func Test_Volume_Tag_Set_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("POST", volumeTagsPath, 200, volumeTagSetPayload)

	h.Require.NoError(h.Execute("volume", "tag", "set", "--volume-ref", volumeTagRefByDigest, "--tag", "prod",
		"--output", "json"))
	out := h.Stdout.String()
	h.Require.Contains(out, `"version_ref": "bdn:weights/llama@b3:aabbccddeeff"`)
	h.Require.Contains(out, `"expires_at": null`)
	h.Require.Contains(out, `"volume_sequence": 10`)
}

func Test_Volume_Tag_Set_ShortensRef(t *testing.T) {
	const digest = "b3:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("POST", volumeTagsPath, 200, map[string]any{
		"namespace": "weights", "volume": "llama", "tag": "prod", "digest": digest,
		"version_ref": "bdn:weights/llama@" + digest, "volume_sequence": 10, "expires_at": nil,
	})

	h.Require.NoError(h.Execute("volume", "tag", "set", "--volume-ref", "bdn:weights/llama@"+digest, "--tag", "prod"))
	out := h.Stdout.String()
	h.Require.Contains(out, "Ref:             bdn:weights/llama@0123456789ab\n")
	// The digest a command writes on its own stays whole.
	h.Require.Contains(out, "Digest:          "+digest+"\n")
}

func Test_Volume_Tag_Set_FullRef(t *testing.T) {
	const digest = "b3:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("POST", volumeTagsPath, 200, map[string]any{
		"namespace": "weights", "volume": "llama", "tag": "prod", "digest": digest,
		"version_ref": "bdn:weights/llama@" + digest, "volume_sequence": 10, "expires_at": nil,
	})

	h.Require.NoError(h.Execute("volume", "tag", "set", "--full-ref", "--volume-ref", "bdn:weights/llama@"+digest,
		"--tag", "prod"))
	h.Require.Contains(h.Stdout.String(), "Ref:             bdn:weights/llama@"+digest+"\n")
}

func Test_Volume_Tag_Set_Namespace(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "tag", "set", "--volume-ref", "bdn:weights", "--tag", "prod")
	h.Require.ErrorContains(err, "--volume-ref bdn:weights/ names a namespace, and a tag belongs to a volume")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Tag_Set_Path(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "tag", "set", "--volume-ref", "bdn:weights/llama:canary/config", "--tag", "prod")
	h.Require.ErrorContains(err, "names a path, and a tag names a whole version")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Tag_Set_BadTag(t *testing.T) {
	for _, tag := range []string{
		"a/b", "a/", "/b", "a@b", "a:b", ".hidden", "",
		// Trimmed by the ref parser, so only the comparison against the
		// flag value catches it.
		"prod ",
		strings.Repeat("x", 129),
	} {
		t.Run(tag, func(t *testing.T) {
			h := NewCommandHarness(t)
			m := h.MockManagementAPI()

			err := h.Execute("volume", "tag", "set", "--volume-ref", volumeTagRefByDigest, "--tag", tag)
			h.Require.ErrorContains(err, "--tag")
			h.Require.ErrorContains(err, "must begin with a letter, digit, or underscore")
			h.Require.Equal(int(public.ExitUsage), h.ExitCode)
			h.Require.Empty(m.Calls())
		})
	}
}

func Test_Volume_Tag_Set_Conflict(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("POST", volumeTagsPath, 409, volumeTagConflictPayload)

	err := h.Execute("volume", "tag", "set", "--volume-ref", volumeTagRefByDigest, "--tag", "prod",
		"--output", "json")
	h.Require.ErrorContains(err, "volume changed")
	h.Require.Equal(int(public.ExitValidation), h.ExitCode)
	// Nothing retries, so the conflict reaches the caller with its code.
	h.Require.Len(m.Calls(), 1)
	jsonErr := decodeJSONErrorEnvelope(h)
	h.Require.Equal(409, jsonErr.APIStatusCode)
	h.Require.Equal("CONFLICT", jsonErr.APIErrorCode)
	h.Require.Equal("CAS_CONFLICT", jsonErr.APIDetails["reason"])
}

func Test_Volume_Tag_Set_MissingTag(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "tag", "set", "--volume-ref", volumeTagRefByDigest)
	h.Require.ErrorContains(err, `"tag" not set`)
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Tag_Set_Positional(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "tag", "set", "--volume-ref", volumeTagRefByDigest, "--tag", "prod", "canary")
	h.Require.ErrorContains(err, "unknown command")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Tag_Delete_Deleted(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("DELETE", volumeTagDeletePath, 200, volumeTagDeletePayload)

	// Stdin is a buffer and there is no --yes flag, so a prompt would fail
	// this test.
	h.Require.NoError(h.Execute("volume", "tag", "delete", "--volume-ref", "bdn:weights/llama", "--tag", "prod"))
	// The body is empty. No flag sends expected_sequence.
	h.Require.Equal("{}", strings.TrimSpace(m.FindCall("DELETE", volumeTagDeletePath).Body))
	out := h.Stdout.String()
	h.Require.Contains(out, "Tag:             prod\n")
	h.Require.Contains(out, "Deleted:         yes\n")
	h.Require.Contains(out, "Volume sequence: 11\n")
}

func Test_Volume_Tag_Delete_Absent(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("DELETE", volumeTagDeletePath, 200, map[string]any{
		"namespace": "weights", "volume": "llama", "tag": "prod", "deleted": false, "volume_sequence": 11,
	})

	h.Require.NoError(h.Execute("volume", "tag", "delete", "--volume-ref", "bdn:weights/llama", "--tag", "prod"))
	h.Require.Equal(0, h.ExitCode)
	h.Require.Contains(h.Stdout.String(), "Deleted:         no\n")
}

func Test_Volume_Tag_Delete_Selector(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "tag", "delete", "--volume-ref", "bdn:weights/llama:prod", "--tag", "prod")
	h.Require.ErrorContains(err, "--volume-ref bdn:weights/llama:prod names a version, and a tag is deleted from the volume")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Tag_Delete_Path(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "tag", "delete", "--volume-ref", "bdn:weights/llama/config", "--tag", "prod")
	h.Require.ErrorContains(err, "names a path, and a tag belongs to the whole volume")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Tag_Delete_Namespace(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "tag", "delete", "--volume-ref", "bdn:weights", "--tag", "prod")
	h.Require.ErrorContains(err, "names a namespace, and a tag belongs to a volume")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Tag_Delete_Head(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("DELETE", volumeTagsPath+"/head", 200, map[string]any{
		"namespace": "weights", "volume": "llama", "tag": "head", "deleted": true, "volume_sequence": 11,
	})

	h.Require.NoError(h.Execute("volume", "tag", "delete", "--volume-ref", "bdn:weights/llama", "--tag", "head", "--yes"))
	h.Require.NotNil(m.FindCall("DELETE", volumeTagsPath+"/head"))
	h.Require.Contains(h.Stdout.String(), "Deleted:         yes\n")
}

func Test_Volume_Tag_Delete_HeadRequiresYesOffTerminal(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "tag", "delete", "--volume-ref", "bdn:weights/llama", "--tag", "head")
	h.Require.ErrorContains(err, "pass --yes")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Tag_Delete_JSON(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("DELETE", volumeTagDeletePath, 200, volumeTagDeletePayload)

	h.Require.NoError(h.Execute("volume", "tag", "delete", "--volume-ref", "bdn:weights/llama", "--tag", "prod",
		"--output", "json"))
	out := h.Stdout.String()
	h.Require.Contains(out, `"deleted": true`)
	h.Require.Contains(out, `"volume_sequence": 11`)
}

func Test_Volume_Tag_Delete_Conflict(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()
	m.SetRoute("DELETE", volumeTagDeletePath, 409, volumeTagConflictPayload)

	err := h.Execute("volume", "tag", "delete", "--volume-ref", "bdn:weights/llama", "--tag", "prod")
	h.Require.ErrorContains(err, "volume changed")
	h.Require.Equal(int(public.ExitValidation), h.ExitCode)
	h.Require.Len(m.Calls(), 1)
}

func Test_Volume_Tag_Delete_BadTag(t *testing.T) {
	h := NewCommandHarness(t)
	m := h.MockManagementAPI()

	err := h.Execute("volume", "tag", "delete", "--volume-ref", "bdn:weights/llama", "--tag", "a/b")
	h.Require.ErrorContains(err, "must begin with a letter, digit, or underscore")
	h.Require.Equal(int(public.ExitUsage), h.ExitCode)
	h.Require.Empty(m.Calls())
}

func Test_Volume_Tag_Delete_NotFound(t *testing.T) {
	h := NewCommandHarness(t)
	h.MockManagementAPI().SetRoute("DELETE", volumeTagDeletePath, 404, map[string]any{
		"code": "NOT_FOUND", "message": "volume not found",
	})

	err := h.Execute("volume", "tag", "delete", "--volume-ref", "bdn:weights/llama", "--tag", "prod")
	h.Require.ErrorContains(err, "volume not found")
	h.Require.Equal(int(public.ExitNotFound), h.ExitCode)
}

func Test_Volume_BandwidthSummary(t *testing.T) {
	for _, action := range []string{"push", "pull"} {
		for _, format := range []string{"text", "json"} {
			for _, scenario := range []string{"payload", "reuse", "empty", "zero-duration"} {
				t.Run(action+"/"+format+"/"+scenario, func(t *testing.T) {
					h := NewCommandHarness(t)
					var clock atomic.Int64
					h.Context = cmd.WithNow(h.Context, func() time.Time { return volumeTestTime.Add(time.Duration(clock.Load())) })
					fake := withVolumeTransfer(t, h)
					ref := client.VolumeRef{Namespace: "weights", Volume: "llama", Digest: "b3:a1b2"}
					logical, transferred := int64(16<<20), int64(2<<20)
					if scenario == "reuse" || scenario == "empty" {
						transferred = 0
					}
					if scenario == "empty" {
						logical = 0
					}
					fake.PushResult = &client.PushVolumeResult{VersionRef: ref, Files: 1, Bytes: logical, TransferredBytes: transferred}
					fake.PullResult = &client.PullVolumeResult{VersionRef: ref, Files: 1, Bytes: logical, TransferredBytes: transferred}
					setup, phase, next := client.VolumePhaseScan, client.VolumePhaseUpload, client.VolumePhaseCommit
					if action == "pull" {
						setup, phase, next = client.VolumePhaseResolve, client.VolumePhaseDownload, client.VolumePhasePublish
					}
					fake.OnProgress = func(progress func(client.VolumeProgress)) error {
						progress(client.VolumeProgress{Phase: setup})
						clock.Store(int64(time.Second))
						p := client.VolumeProgress{Phase: phase, TotalFiles: 1, TotalBytes: logical}
						progress(p)
						if scenario != "zero-duration" {
							clock.Store(int64(3 * time.Second))
						}
						p.Files, p.Bytes, p.TransferredBytes = 1, logical, transferred
						progress(p)
						progress(client.VolumeProgress{Phase: next})
						clock.Store(int64(4 * time.Second))
						return nil
					}
					args := []string{"volume", action, t.TempDir(), "bdn:weights/llama", "--output", format}
					if action == "pull" {
						args[2], args[3] = args[3], args[2]
					}
					h.Require.NoError(h.Execute(args...))
					rate := float64(1 << 20)
					if scenario == "zero-duration" {
						rate = 0
					}
					if scenario == "reuse" || scenario == "empty" {
						rate = 0
					}
					if format == "json" {
						var result struct {
							Rate  float64 `json:"average_bytes_per_second"`
							Total float64 `json:"duration_seconds"`
						}
						h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &result))
						h.Require.Equal(rate, result.Rate)
						h.Require.Equal(float64(4), result.Total)
						var fields map[string]any
						h.Require.NoError(json.Unmarshal(h.Stdout.Bytes(), &fields))
						h.Require.NotContains(fields, "transferred_bytes")
						h.Require.NotContains(fields, "transfer_duration_seconds")
					} else {
						wantRate := "0 B/s"
						if rate > 0 {
							wantRate = "1.0 MiB/s"
						}
						h.Require.Contains(h.Stdout.String(), "Bandwidth: "+wantRate)
						h.Require.NotContains(h.Stdout.String(), "Transferred:")
						h.Require.Contains(h.Stdout.String(), "4s")
					}
					if scenario == "empty" {
						h.Require.Contains(h.Stderr.String(), "1/1 files, 0 B/s")
					} else {
						h.Require.Contains(h.Stderr.String(), "1/1 files, 16.0 MiB/16.0 MiB")
					}
				})
			}
		}
	}
}

func Test_Volume_LiveBandwidthDropsDuringStall(t *testing.T) {
	for _, action := range []string{"push", "pull"} {
		t.Run(action, func(t *testing.T) {
			h := NewCommandHarness(t)
			ticks := make(chan time.Time, 1)
			var stopped atomic.Int64
			h.Context = cmd.WithTicker(h.Context, func(interval time.Duration) (<-chan time.Time, func()) {
				h.Require.Equal(2*time.Second, interval)
				return ticks, func() { stopped.Add(1) }
			})
			var clock atomic.Int64
			h.Context = cmd.WithNow(h.Context, func() time.Time { return volumeTestTime.Add(time.Duration(clock.Load())) })
			fake := withVolumeTransfer(t, h)
			output := make(volumeProgressOutput, 32)
			phase := client.VolumePhaseUpload
			if action == "pull" {
				phase = client.VolumePhaseDownload
			}
			fake.OnProgress = func(progress func(client.VolumeProgress)) error {
				p := client.VolumeProgress{Phase: phase, TotalFiles: 1, TotalBytes: 16 << 20}
				progress(p)
				clock.Store(int64(2 * time.Second))
				p.TransferredBytes = 2 << 20 // Payload arrives before a file or chunk completes.
				progress(p)
				ticks <- volumeTestTime.Add(2 * time.Second)
				waitFor := func(text string) error {
					timer := time.NewTimer(10 * time.Second)
					defer timer.Stop()
					for {
						select {
						case line := <-output:
							if strings.Contains(line, text) {
								return nil
							}
						case <-timer.C:
							return fmt.Errorf("did not display %s during transfer", text)
						}
					}
				}
				if err := waitFor("0/1 files, 0 B/16.0 MiB, 1.0 MiB/s"); err != nil {
					return err
				}
				clock.Store(int64(4 * time.Second))
				// No callback: trigger a tick to refresh the rate to zero.
				ticks <- volumeTestTime.Add(4 * time.Second)
				if err := waitFor("0/1 files, 0 B/16.0 MiB, 0 B/s"); err != nil {
					return err
				}
				p.Files, p.Bytes = 1, 16<<20
				progress(p)
				return nil
			}
			args := []string{"volume", action, t.TempDir(), "bdn:weights/llama"}
			if action == "pull" {
				args[2], args[3] = args[3], args[2]
			}
			h.Require.NoError(cmd.Execute(h.Context, cmd.ExecuteOptions{Args: args, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: output}))
			h.Require.Equal(int64(1), stopped.Load())
		})
	}
}

// volumeHostingVolumePayload is a volume as the management API renders it.
var volumeHostingVolumePayload = map[string]any{
	"name": "llama", "namespace": "weights", "sequence": 7, "updated_at": volumeTestTime,
	"version_ref": "bdn:weights/llama", "versions_alive": 1, "versions_tombstoned": 0,
	"versions_untagged": 0, "versions_expiring": 0, "tag_count": 0, "tags": []any{},
}

// Test_Volume_Hosting_ReachesTheAPI runs every command that calls the
// management API with --hosting, and checks the API saw it: as a query
// parameter on a read and in the body of a write.
func Test_Volume_Hosting_ReachesTheAPI(t *testing.T) {
	empty := map[string]any{"items": []any{}, "pagination": map[string]any{"has_more": false}}
	tests := []struct {
		name, method, path string
		reply              map[string]any
		args               []string
	}{
		{"ls namespaces", "GET", "/v1/volumes/namespaces", empty, []string{"volume", "ls"}},
		{"ls volumes", "GET", "/v1/volumes", empty, []string{"volume", "ls", "bdn:weights"}},
		{"stat volume", "GET", "/v1/volumes/weights/llama", volumeHostingVolumePayload,
			[]string{"volume", "stat", "bdn:weights/llama"}},
		{"stat version", "GET", "/v1/volumes/weights/llama/versions/:prod", volumeVersionPayload,
			[]string{"volume", "stat", "bdn:weights/llama:prod"}},
		{"versions", "GET", "/v1/volumes/weights/llama/versions",
			map[string]any{"volume_sequence": 9, "versions": []any{}},
			[]string{"volume", "versions", "bdn:weights/llama"}},
		{"rm version", "DELETE", "/v1/volumes/weights/llama/versions/@b3:aabbccddeeff", map[string]any{
			"namespace": "weights", "volume": "llama", "digest": "b3:aabbccddeeff",
			"version_ref": "bdn:weights/llama@b3:aabbccddeeff", "lifecycle": "TOMBSTONED",
			"delete_after": volumeTestTime, "volume_sequence": 10,
		}, []string{"volume", "rm", "--yes", "bdn:weights/llama@b3:aabbccddeeff"}},
		{"rm volume", "DELETE", "/v1/volumes/weights/llama", map[string]any{
			"namespace": "weights", "name": "llama", "versions_deleted": 4, "volume_sequence": 11,
		}, []string{"volume", "rm", "--recursive", "--yes", "bdn:weights/llama"}},
		{"restore", "POST", "/v1/volumes/weights/llama/versions/@b3:aabbccddeeff/restore", map[string]any{
			"namespace": "weights", "volume": "llama", "digest": "b3:aabbccddeeff",
			"version_ref": "bdn:weights/llama@b3:aabbccddeeff", "lifecycle": "ALIVE",
			"volume_sequence": 12,
		}, []string{"volume", "restore", "bdn:weights/llama@b3:aabbccddeeff"}},
		{"update", "PATCH", volumeUpdatePath, volumeUpdatePayload,
			[]string{"volume", "update", "bdn:weights/llama", "--clear-expires-at", "--yes"}},
		{"tag set", "POST", volumeTagsPath, volumeTagSetPayload,
			[]string{"volume", "tag", "set", "--volume-ref", volumeTagRefByDigest, "--tag", "prod"}},
		{"tag delete", "DELETE", volumeTagDeletePath, volumeTagDeletePayload,
			[]string{"volume", "tag", "delete", "--volume-ref", "bdn:weights/llama", "--tag", "prod"}},
		{"sync start", "POST", "/v1/volumes/syncs", volumeSyncPayload("vsync-1", "PENDING"),
			[]string{"volume", "sync", "start", "--source", "hf://org/model", "--dest", "bdn:weights/llama"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := NewCommandHarness(t)
			m := h.MockManagementAPI()
			m.SetRoute(tc.method, tc.path, 200, tc.reply)

			h.Require.NoError(h.Execute(append(tc.args, "--hosting", "single-tenant")...))
			call := m.FindCall(tc.method, tc.path)
			if tc.method == "GET" {
				h.Require.Equal("SINGLE_TENANT", call.Query().Get("hosting"))
				return
			}
			var body map[string]any
			h.Require.NoError(json.Unmarshal([]byte(call.Body), &body))
			h.Require.Equal("SINGLE_TENANT", body["hosting"])
		})
	}
}

// Test_Volume_Hosting_ReachesTheTransfer checks the commands that read or
// write a volume's contents hand --hosting to the transfer, which uses it for
// the token exchange, and hand it nothing without the flag.
func Test_Volume_Hosting_ReachesTheTransfer(t *testing.T) {
	for _, hosting := range []struct {
		flag string
		want client.VolumeHosting
	}{
		{"self-hosted", client.VolumeHostingSelfHosted},
		{"", ""},
	} {
		run := func(h *CommandHarness, args ...string) {
			if hosting.flag != "" {
				args = append(args, "--hosting", hosting.flag)
			}
			h.Require.NoError(h.Execute(args...))
		}

		h := NewCommandHarness(t)
		fake := withVolumeTransfer(t, h)
		fake.Contents = map[string]string{"/config/model.json": "{}"}
		run(h, "volume", "cat", "bdn:weights/llama/config/model.json")
		h.Require.Equal(hosting.want, fake.PullOptions.Hosting, "cat")

		h = NewCommandHarness(t)
		fake = withVolumeTransfer(t, h)
		run(h, "volume", "ls", "bdn:weights/llama")
		h.Require.Equal(hosting.want, fake.ManifestOptions.Hosting, "ls")

		h = NewCommandHarness(t)
		fake = withVolumeTransfer(t, h)
		run(h, "volume", "stat", "bdn:weights/llama/config/model.json")
		h.Require.Equal(hosting.want, fake.ManifestOptions.Hosting, "stat")

		h = NewCommandHarness(t)
		fake = withVolumeTransfer(t, h)
		fake.PushResult = &client.PushVolumeResult{
			VersionRef: client.VolumeRef{Namespace: "weights", Volume: "llama", Digest: "b3:a1b2"},
		}
		run(h, "volume", "push", t.TempDir(), "bdn:weights/llama")
		h.Require.Equal(hosting.want, fake.PushOptions.Hosting, "push")

		h = NewCommandHarness(t)
		fake = withVolumeTransfer(t, h)
		fake.PullResult = &client.PullVolumeResult{
			VersionRef: client.VolumeRef{Namespace: "weights", Volume: "llama", Digest: "b3:a1b2"},
		}
		run(h, "volume", "pull", "bdn:weights/llama", t.TempDir())
		h.Require.Equal(hosting.want, fake.PullOptions.Hosting, "pull")
	}
}

func Test_Volume_Hosting_RefusesAnUnknownValue(t *testing.T) {
	h := NewCommandHarness(t)
	err := h.Execute("volume", "ls", "--hosting", "private")
	h.Require.ErrorContains(err, "baseten-cloud")
}

// volumeTokenAPI fakes both sides of a volume token: the management API's
// exchange, which mints numbered tokens, and the volume API, which records the
// token each request carries and refuses the ones marked refused. Every other
// volume API request answers not found, so commands fail once they have sent
// their token, which is all these tests look at.
type volumeTokenAPI struct {
	t *testing.T

	mu      sync.Mutex
	ttl     time.Duration
	minted  []string
	sent    []string
	refused map[string]bool
}

func newVolumeTokenAPI(h *CommandHarness) *volumeTokenAPI {
	// Each Execute is a separate invocation sharing this keyring, which is
	// where the cache carries tokens from one to the next.
	keyring.MockInit()
	h.T.Cleanup(keyring.MockInit)
	api := &volumeTokenAPI{t: h.T, ttl: time.Hour, refused: map[string]bool{}}

	volumes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		api.mu.Lock()
		if ok {
			api.sent = append(api.sent, token)
		}
		refused := api.refused[token]
		api.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if !ok || refused {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"UNAUTHENTICATED","message":"token refused"}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"NOT_FOUND","message":"no such volume"}}`))
	}))
	h.T.Cleanup(volumes.Close)

	h.MockManagementAPI().SetRouteFunc("POST", "/v1/volumes/token", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Scopes     []string `json:"scopes"`
			Namespaces []string `json:"namespaces"`
			Volumes    []string `json:"volumes"`
			Hosting    string   `json:"hosting"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		api.mu.Lock()
		token := fmt.Sprintf("vt-%d", len(api.minted)+1)
		api.minted = append(api.minted, token)
		ttl := api.ttl
		api.mu.Unlock()
		hosting := req.Hosting
		if hosting == "" {
			hosting = "BASETEN_CLOUD"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":        token,
			"bdn_endpoint": volumes.URL,
			"expires_at":   time.Now().Add(ttl).UTC().Format(time.RFC3339),
			"scopes":       req.Scopes,
			"namespaces":   req.Namespaces,
			"volumes":      req.Volumes,
			"hosting":      hosting,
		})
	})
	return api
}

// run executes one invocation, which is expected to fail at the volume API,
// and returns the distinct tokens it sent there, in order.
func (a *volumeTokenAPI) run(h *CommandHarness, args ...string) []string {
	a.t.Helper()
	h.Require.Error(h.Execute(args...))
	a.mu.Lock()
	defer a.mu.Unlock()
	sent := slices.Compact(a.sent)
	a.sent = nil
	return sent
}

func (a *volumeTokenAPI) mintedTokens() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.minted)
}

func (a *volumeTokenAPI) refuse(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refused[token] = true
}

func Test_Volume_Ls_ReusesCachedToken(t *testing.T) {
	h := NewCommandHarness(t)
	api := newVolumeTokenAPI(h)
	h.Require.Equal([]string{"vt-1"}, api.run(h, "volume", "ls", "bdn:models/llama"))
	h.Require.Equal([]string{"vt-1"}, api.run(h, "volume", "ls", "bdn:models/llama"))
	h.Require.Equal([]string{"vt-1"}, api.mintedTokens())
}

func Test_Volume_Ls_ReusesPushToken(t *testing.T) {
	// A push's token also carries PULL, which covers a read.
	h := NewCommandHarness(t)
	api := newVolumeTokenAPI(h)
	h.Require.Equal([]string{"vt-1"}, api.run(h, "volume", "push", t.TempDir(), "bdn:models/llama"))
	h.Require.Equal([]string{"vt-1"}, api.run(h, "volume", "ls", "bdn:models/llama"))
	h.Require.Equal([]string{"vt-1"}, api.mintedTokens())
}

func Test_Volume_Push_DoesNotReuseReadToken(t *testing.T) {
	h := NewCommandHarness(t)
	api := newVolumeTokenAPI(h)
	h.Require.Equal([]string{"vt-1"}, api.run(h, "volume", "ls", "bdn:models/llama"))
	h.Require.Equal([]string{"vt-2"}, api.run(h, "volume", "push", t.TempDir(), "bdn:models/llama"))
	h.Require.Equal([]string{"vt-1", "vt-2"}, api.mintedTokens())
}

func Test_Volume_Ls_DoesNotReuseTokenForOtherTarget(t *testing.T) {
	h := NewCommandHarness(t)
	api := newVolumeTokenAPI(h)
	h.Require.Equal([]string{"vt-1"}, api.run(h, "volume", "ls", "bdn:models/llama"))
	h.Require.Equal([]string{"vt-2"}, api.run(h, "volume", "ls", "bdn:models/llama", "--hosting", "single-tenant"))
	h.Require.Equal([]string{"vt-3"}, api.run(h, "volume", "ls", "bdn:models/mistral"))
	h.Require.Equal([]string{"vt-4"}, api.run(h, "volume", "ls", "bdn:other/llama"))
	// Each is still cached for its own target.
	h.Require.Equal([]string{"vt-2"}, api.run(h, "volume", "ls", "bdn:models/llama", "--hosting", "single-tenant"))
	h.Require.Equal([]string{"vt-1"}, api.run(h, "volume", "ls", "bdn:models/llama"))
}

func Test_Volume_Ls_DoesNotReuseTokenNearExpiry(t *testing.T) {
	// Inside the CLI's reuse margin, but outside the SDK's refresh margin, so
	// the run that minted it still uses it.
	h := NewCommandHarness(t)
	api := newVolumeTokenAPI(h)
	api.ttl = 150 * time.Second
	h.Require.Equal([]string{"vt-1"}, api.run(h, "volume", "ls", "bdn:models/llama"))
	h.Require.Equal([]string{"vt-2"}, api.run(h, "volume", "ls", "bdn:models/llama"))
}

func Test_Volume_Ls_ForgetsRefusedToken(t *testing.T) {
	h := NewCommandHarness(t)
	api := newVolumeTokenAPI(h)
	h.Require.Equal([]string{"vt-1"}, api.run(h, "volume", "ls", "bdn:models/llama"))
	api.refuse("vt-1")
	// The cached token is tried, refused, and replaced within the run.
	h.Require.Equal([]string{"vt-1", "vt-2"}, api.run(h, "volume", "ls", "bdn:models/llama"))
	// The next run goes straight to the replacement.
	h.Require.Equal([]string{"vt-2"}, api.run(h, "volume", "ls", "bdn:models/llama"))
	h.Require.Equal([]string{"vt-1", "vt-2"}, api.mintedTokens())
}
