package e2etests

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// e2eVolumeNamespace holds every volume these tests create. Namespaces come
// into existence on first push and cannot be removed, so this is a fixed name
// rather than a per-run one; the volume within it is what varies.
const e2eVolumeNamespace = "cli-e2e"

const e2eVolumeSyncSource = "hf://hf-internal-testing/tiny-random-bert"

// The tree pushed and read back. Nested so a listing has a directory to
// derive, a pull has one to recreate, and slash-boundary matching has depth to
// get wrong.
var e2eVolumeFiles = map[string]string{
	"weights.bin":         "not really weights, but bytes all the same\n",
	"tokenizer.json":      `{"e2e":"tokenizer"}` + "\n",
	"nested/config.json":  `{"e2e":"nested config"}` + "\n",
	"nested/notes/why.md": "# why\n\nA third level, so slash-boundary matching has depth to get wrong.\n",
}

// TestE2EVolumeLifecycle pushes a directory as a volume version, reads it back
// through every volume command, pulls it whole and narrowed, re-pushes to
// confirm the second push reuses what the first stored, and then deletes and
// restores its way back to an empty volume. It also sets and clears the
// volume's expiration time.
//
// The organization behind the e2e key needs volumes enabled. A missing
// prerequisite fails rather than skips, so a misconfigured environment does
// not read as a pass.
func TestE2EVolumeLifecycle(t *testing.T) {
	e := newE2E(t)
	v := newVolumeLifecycle(e)
	e.run("Push", v.Push)
	e.run("Inventory", v.Inventory)
	e.run("Entries", v.Entries)
	e.run("Pull", v.Pull)
	e.run("Repush", v.Repush)
	e.run("Expiration", v.Expiration)
	e.run("Delete", v.Delete)
}

// TestE2EVolumeTags sets, moves and deletes tags on a volume with two versions
// and changes their expiration times. It uses a volume of its own because the
// lifecycle's Delete step counts versions, tombstones included, and a second
// version would break those counts.
func TestE2EVolumeTags(t *testing.T) {
	e := newE2E(t)
	suffix := randomSuffix(t)
	v := &volumeTagsLifecycle{
		ref:       "bdn:" + e2eVolumeNamespace + "/tags-" + suffix,
		tag:       "e2e-" + suffix,
		expiring:  "nightly-" + suffix,
		sourceDir: writeVolumeTree(t),
	}
	t.Cleanup(func() {
		ctx, cancel := e.cleanupTimeout(30 * time.Second)
		defer cancel()
		if _, errOut, err := e.cliCtx(ctx,
			"volume", "rm", "--recursive", "--yes", v.ref); err != nil {
			t.Logf("cleanup delete of volume %s failed: %v\nstderr: %s", v.ref, err, errOut)
		}
	})
	steps := []struct {
		name string
		run  func(*e2eEnv)
	}{
		{"PushTwo", v.PushTwo},
		{"SetByDigest", v.SetByDigest},
		{"MoveToHead", v.MoveToHead},
		{"Expiring", v.Expiring},
		{"ClearExpiry", v.ClearExpiry},
		{"Head", v.Head},
		{"Delete", v.Delete},
	}
	for _, step := range steps {
		if !e.run(step.name, step.run) {
			t.FailNow()
		}
	}
}

type volumeTagsLifecycle struct {
	ref       string
	tag       string
	expiring  string
	sourceDir string

	// Captured by PushTwo. A is the first version and B the second, which
	// head points at until the Head step moves it back to A.
	digestA string
	digestB string
}

// volumeTagSetResult mirrors the JSON `baseten volume tag set` writes.
type volumeTagSetResult struct {
	VersionRef string  `json:"version_ref"`
	Tag        string  `json:"tag"`
	Digest     string  `json:"digest"`
	ExpiresAt  *string `json:"expires_at"`
}

// volumeTagDeleteResult mirrors the JSON `baseten volume tag delete` writes.
type volumeTagDeleteResult struct {
	Tag     string `json:"tag"`
	Deleted bool   `json:"deleted"`
}

// pushVersion publishes the source tree and returns the push result with the
// digest cut out of its version ref.
func (v *volumeTagsLifecycle) pushVersion(e *e2eEnv) (volumePushResult, string) {
	e.T.Helper()
	out := e.mustCLI("volume", "push", v.sourceDir, v.ref, "--output", "json")
	var result volumePushResult
	e.NoError(json.Unmarshal([]byte(out), &result))
	_, digest, found := strings.Cut(result.VersionRef, "@")
	e.True(found, "version ref %q carries no digest", result.VersionRef)
	return result, digest
}

// setTag runs `volume tag set` with any further flags and decodes what it wrote.
func (v *volumeTagsLifecycle) setTag(e *e2eEnv, ref, tag string, flags ...string) volumeTagSetResult {
	e.T.Helper()
	args := append([]string{"volume", "tag", "set", "--volume-ref", ref, "--tag", tag}, flags...)
	out := e.mustCLI(append(args, "--output", "json")...)
	var result volumeTagSetResult
	e.NoError(json.Unmarshal([]byte(out), &result))
	return result
}

// statVersionDigest resolves a version ref through `volume stat`.
func (v *volumeTagsLifecycle) statVersionDigest(e *e2eEnv, ref string) string {
	e.T.Helper()
	out := e.mustCLI("volume", "stat", ref, "--output", "json")
	var version struct {
		Digest string `json:"digest"`
	}
	e.NoError(json.Unmarshal([]byte(out), &version))
	return version.Digest
}

func (v *volumeTagsLifecycle) PushTwo(e *e2eEnv) {
	e.step("pushing two versions of %s", v.ref)
	_, v.digestA = v.pushVersion(e)
	// One more file, so the second push publishes a new version instead of
	// finding the first one again.
	e.NoError(os.WriteFile(filepath.Join(v.sourceDir, "extra.txt"),
		[]byte("a second version\n"), 0o644))
	second, digestB := v.pushVersion(e)
	v.digestB = digestB
	e.NotEqual(v.digestA, v.digestB)
	e.True(second.HeadUpdated)
}

func (v *volumeTagsLifecycle) SetByDigest(e *e2eEnv) {
	e.step("setting %s on the first version", v.tag)
	result := v.setTag(e, v.ref+"@"+v.digestA, v.tag)
	e.Equal(v.ref+"@"+v.digestA, result.VersionRef)
	e.Equal(v.tag, result.Tag)
	e.Equal(v.digestA, result.Digest)
	e.Nil(result.ExpiresAt)
	e.Equal(v.digestA, v.statVersionDigest(e, v.ref+":"+v.tag))
}

func (v *volumeTagsLifecycle) MoveToHead(e *e2eEnv) {
	e.step("moving %s to the version head points at", v.tag)
	result := v.setTag(e, v.ref, v.tag)
	e.Equal(v.digestB, result.Digest)
	e.Equal(v.digestB, v.statVersionDigest(e, v.ref+":"+v.tag))
}

func (v *volumeTagsLifecycle) Expiring(e *e2eEnv) {
	e.step("setting %s with an expiration time", v.expiring)
	// The API requires a future time.
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	result := v.setTag(e, v.ref+"@"+v.digestA, v.expiring,
		"--expires-at", deadline.Format(time.RFC3339))
	e.NotNil(result.ExpiresAt)
	expiresAt, err := time.Parse(time.RFC3339, *result.ExpiresAt)
	e.NoError(err)
	e.True(expiresAt.Equal(deadline), "set reported %s, sent %s", *result.ExpiresAt, deadline)

	// The volume lists the tag with the same expiration the set reported.
	out := e.mustCLI("volume", "stat", v.ref, "--output", "json")
	var volume struct {
		Tags []struct {
			Name      string  `json:"name"`
			ExpiresAt *string `json:"expires_at"`
		} `json:"tags"`
	}
	e.NoError(json.Unmarshal([]byte(out), &volume))
	for _, tag := range volume.Tags {
		if tag.Name != v.expiring {
			continue
		}
		e.NotNil(tag.ExpiresAt)
		listed, err := time.Parse(time.RFC3339, *tag.ExpiresAt)
		e.NoError(err)
		e.True(listed.Equal(expiresAt), "stat lists %s, set reported %s", *tag.ExpiresAt, *result.ExpiresAt)
		return
	}
	e.T.Fatalf("tag %q not in the volume's tags", v.expiring)
}

func (v *volumeTagsLifecycle) ClearExpiry(e *e2eEnv) {
	e.step("setting %s again without an expiration time", v.expiring)
	result := v.setTag(e, v.ref+"@"+v.digestA, v.expiring)
	e.Nil(result.ExpiresAt)
}

func (v *volumeTagsLifecycle) Head(e *e2eEnv) {
	e.step("moving head back to the first version")
	result := v.setTag(e, v.ref+"@"+v.digestA, "head", "--yes")
	e.Equal(v.digestA, result.Digest)

	out := e.mustCLI("volume", "stat", v.ref, "--output", "json")
	var volume struct {
		Head *struct {
			Digest string `json:"digest"`
		} `json:"head"`
	}
	e.NoError(json.Unmarshal([]byte(out), &volume))
	e.NotNil(volume.Head)
	e.Equal(v.digestA, volume.Head.Digest)
}

func (v *volumeTagsLifecycle) Delete(e *e2eEnv) {
	e.step("deleting %s twice", v.tag)
	out := e.mustCLI("volume", "tag", "delete", "--volume-ref", v.ref, "--tag", v.tag, "--output", "json")
	var result volumeTagDeleteResult
	e.NoError(json.Unmarshal([]byte(out), &result))
	e.Equal(v.tag, result.Tag)
	e.True(result.Deleted)

	_, _, err := e.cli("volume", "stat", v.ref+":"+v.tag)
	e.ErrorContains(err, "exit 4")

	// Deleting a tag the volume no longer has succeeds and says so.
	out = e.mustCLI("volume", "tag", "delete", "--volume-ref", v.ref, "--tag", v.tag, "--output", "json")
	e.NoError(json.Unmarshal([]byte(out), &result))
	e.False(result.Deleted)
}

// TestE2EVolumeSync starts a small anonymous Hugging Face sync and exercises
// the complete volume-sync CLI surface against the resulting durable job.
// Cancel is sent after the job is READY, which verifies the endpoint's
// idempotent terminal behavior without racing or discarding the artifact used
// by the other assertions.
func TestE2EVolumeSync(t *testing.T) {
	e := newE2E(t)
	s := newVolumeSyncLifecycle(e)
	steps := []struct {
		name string
		run  func(*e2eEnv)
	}{
		{"Start", s.Start},
		{"Describe", s.Describe},
		{"List", s.List},
		{"Stat", s.Stat},
		{"ListEntries", s.ListEntries},
		{"Cat", s.Cat},
		{"Pull", s.Pull},
		{"Versions", s.Versions},
		{"Cancel", s.Cancel},
	}
	for _, step := range steps {
		if !e.run(step.name, step.run) {
			t.FailNow()
		}
	}
}

type volumeSyncLifecycle struct {
	baseRef     string
	destination string
	started     e2eVolumeSync
	versionRef  string
	configOut   string
}

func newVolumeSyncLifecycle(e *e2eEnv) *volumeSyncLifecycle {
	e.T.Helper()
	suffix := randomSuffix(e.T)
	s := &volumeSyncLifecycle{
		baseRef: "bdn:" + e2eVolumeNamespace + "/sync-" + suffix,
	}
	s.destination = s.baseRef + ":e2e"
	e.T.Cleanup(func() {
		ctx, cancel := e.cleanupTimeout(30 * time.Second)
		defer cancel()
		if _, errOut, err := e.cliCtx(ctx,
			"volume", "rm", "--recursive", "--yes", s.baseRef); err != nil {
			e.T.Logf("cleanup delete of volume %s failed: %v\nstderr: %s", s.baseRef, err, errOut)
		}
	})
	return s
}

func (s *volumeSyncLifecycle) Start(e *e2eEnv) {
	ctx, cancel := e.timeout(10 * time.Minute)
	defer cancel()
	startOut := e.mustCLICtx(ctx,
		"volume", "sync", "start",
		"--source", e2eVolumeSyncSource,
		"--dest", s.destination,
		"--include", "config.json",
		"--exclude", "*.md",
		"--wait",
		"--output", "json")
	s.started = parseVolumeSync(e, startOut)
	e.Equal("READY", s.started.Status)
	e.Equal(e2eVolumeSyncSource, s.started.Source.URI)
	e.Equal([]string{"config.json"}, s.started.Source.Include)
	e.Equal([]string{"*.md"}, s.started.Source.Exclude)
	e.Equal(s.destination, s.started.Destination.Ref)
	e.NotEmpty(s.started.SyncID)
	e.NotNil(s.started.VolumeVersionID)
	e.NotEmpty(*s.started.VolumeVersionID)
	e.NotNil(s.started.VersionRef)
	e.NotEmpty(*s.started.VersionRef)
	e.NotNil(s.started.ContentDigest)
	e.Regexp(`^b3:[0-9a-f]{64}$`, *s.started.ContentDigest)
	e.NotNil(s.started.TotalSizeBytes)
	e.Positive(*s.started.TotalSizeBytes)
	e.NotNil(s.started.CompletedAt)
	e.Nil(s.started.Error)
	s.versionRef = *s.started.VersionRef
}

func (s *volumeSyncLifecycle) Describe(e *e2eEnv) {
	described := parseVolumeSync(e, e.mustCLI(
		"volume", "sync", "describe",
		"--sync-id", s.started.SyncID,
		"--output", "json"))
	e.Equal(s.started.SyncID, described.SyncID)
	e.Equal("READY", described.Status)
	e.Equal(s.started.VersionRef, described.VersionRef)
}

func (s *volumeSyncLifecycle) List(e *e2eEnv) {
	listOut := e.mustCLI(
		"volume", "sync", "list",
		"--dest", s.destination,
		"--output", "json")
	var listed struct {
		Items []e2eVolumeSync `json:"items"`
	}
	e.NoError(json.Unmarshal([]byte(listOut), &listed))
	e.NotEmpty(listed.Items)
	found := false
	for _, item := range listed.Items {
		if item.SyncID == s.started.SyncID {
			e.Equal("READY", item.Status)
			e.Equal(s.destination, item.Destination.Ref)
			found = true
			break
		}
	}
	e.True(found, "sync %q not in destination-filtered listing", s.started.SyncID)
}

func (s *volumeSyncLifecycle) Stat(e *e2eEnv) {
	statOut := e.mustCLI("volume", "stat", s.versionRef, "--output", "json")
	var stat struct {
		VersionRef    string `json:"version_ref"`
		ContentDigest string `json:"digest"`
	}
	e.NoError(json.Unmarshal([]byte(statOut), &stat))
	e.Equal(s.versionRef, stat.VersionRef)
	e.Equal(*s.started.ContentDigest, stat.ContentDigest)
}

func (s *volumeSyncLifecycle) ListEntries(e *e2eEnv) {
	entries := parseVolumeEntryList(e, e.mustCLI(
		"volume", "ls", "--recursive", s.versionRef, "--output", "json"))
	e.Equal(s.versionRef, entries.VersionRef)
	e.Equal("file", volumeEntryKinds(entries)["/config.json"])
}

func (s *volumeSyncLifecycle) Cat(e *e2eEnv) {
	s.configOut = e.mustCLI("volume", "cat", s.versionRef+"/config.json")
	var sourceConfig map[string]any
	e.NoError(json.Unmarshal([]byte(s.configOut), &sourceConfig))
	e.NotEmpty(sourceConfig["model_type"])
}

func (s *volumeSyncLifecycle) Pull(e *e2eEnv) {
	pullDir := e.T.TempDir()
	pullOut := e.mustCLI("volume", "pull", s.versionRef, pullDir, "--output", "json")
	var pulled volumePullResult
	e.NoError(json.Unmarshal([]byte(pullOut), &pulled))
	e.Equal(s.versionRef, pulled.VersionRef)
	e.Equal(int64(1), pulled.Files)
	pulledConfig, err := os.ReadFile(filepath.Join(pullDir, "config.json"))
	e.NoError(err)
	e.JSONEq(s.configOut, string(pulledConfig))
}

func (s *volumeSyncLifecycle) Versions(e *e2eEnv) {
	versionsOut := e.mustCLI("volume", "versions", s.baseRef, "--output", "json")
	var versions struct {
		Versions []struct {
			VersionRef string `json:"version_ref"`
		} `json:"versions"`
	}
	e.NoError(json.Unmarshal([]byte(versionsOut), &versions))
	versionFound := false
	for _, version := range versions.Versions {
		if version.VersionRef == s.versionRef {
			versionFound = true
			break
		}
	}
	e.True(versionFound, "version %q not in volume history", s.versionRef)
}

func (s *volumeSyncLifecycle) Cancel(e *e2eEnv) {
	canceled := parseVolumeSync(e, e.mustCLI(
		"volume", "sync", "cancel",
		"--sync-id", s.started.SyncID,
		"--output", "json"))
	e.Equal("READY", canceled.Status)
	e.Equal(s.started.VersionRef, canceled.VersionRef)
}

// e2eVolumeSync mirrors the fields asserted from every volume-sync command.
type e2eVolumeSync struct {
	SyncID string `json:"sync_id"`
	Status string `json:"status"`
	Source struct {
		URI     string   `json:"uri"`
		Include []string `json:"include"`
		Exclude []string `json:"exclude"`
	} `json:"source"`
	Destination struct {
		Ref string `json:"ref"`
	} `json:"destination"`
	VolumeVersionID *string `json:"volume_version_id"`
	VersionRef      *string `json:"version_ref"`
	ContentDigest   *string `json:"content_digest"`
	TotalSizeBytes  *int64  `json:"total_size_bytes"`
	CompletedAt     *string `json:"completed_at"`
	Error           *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func parseVolumeSync(e *e2eEnv, out string) e2eVolumeSync {
	e.T.Helper()
	var sync e2eVolumeSync
	e.NoError(json.Unmarshal([]byte(out), &sync))
	return sync
}

// volumeLifecycle holds the state shared across the volume sub-tests. Created
// by [newVolumeLifecycle], which also materializes the source tree.
type volumeLifecycle struct {
	name      string
	ref       string
	tag       string
	sourceDir string

	// Captured by Push and asserted against by everything after it.
	versionRef string
	digest     string
	files      int64
	bytes      int64
	pushToken  string
}

// volumeUpdateResult mirrors the JSON `baseten volume update` writes.
type volumeUpdateResult struct {
	ExpiresAt *string `json:"expires_at"`
}

// volumePushResult mirrors the JSON `baseten volume push` writes.
type volumePushResult struct {
	VersionRef     string   `json:"version_ref"`
	Sequence       int64    `json:"sequence"`
	HeadUpdated    bool     `json:"head_updated"`
	HeadMoveDenied bool     `json:"head_move_denied"`
	TagsApplied    []string `json:"tags_applied"`
	Files          int64    `json:"files"`
	Bytes          int64    `json:"bytes"`
	Chunks         int64    `json:"chunks"`
	ChunksUnique   int64    `json:"chunks_unique"`
	ChunksReused   int64    `json:"chunks_reused"`
	ChunksExisting int64    `json:"chunks_existing"`
}

// volumePullResult mirrors the JSON `baseten volume pull` writes.
type volumePullResult struct {
	VersionRef    string   `json:"version_ref"`
	DestDir       string   `json:"dest_dir"`
	Files         int64    `json:"files"`
	Bytes         int64    `json:"bytes"`
	SelectedFiles int64    `json:"selected_files"`
	TotalFiles    int64    `json:"total_files"`
	ChunksFetched int64    `json:"chunks_fetched"`
	ChunksReused  int64    `json:"chunks_reused"`
	Warnings      []string `json:"warnings"`
}

// volumeEntryList mirrors the JSON `baseten volume ls` writes for a ref naming
// a volume or a version.
type volumeEntryList struct {
	VersionRef string `json:"version_ref"`
	Items      []struct {
		Path       string `json:"path"`
		Kind       string `json:"kind"`
		SizeBytes  int64  `json:"size_bytes"`
		Mode       string `json:"mode"`
		LinkTarget string `json:"link_target"`
	} `json:"items"`
}

func newVolumeLifecycle(e *e2eEnv) *volumeLifecycle {
	suffix := randomSuffix(e.T)
	v := &volumeLifecycle{
		name: "vol-" + suffix,
		tag:  "e2e-" + suffix,
	}
	v.ref = "bdn:" + e2eVolumeNamespace + "/" + v.name
	v.sourceDir = writeVolumeTree(e.T)

	// The volume itself cannot be removed, only emptied, so a run that fails
	// partway leaves a named-for-the-run volume with no live versions rather
	// than one holding whatever it managed to push.
	e.T.Cleanup(func() {
		ctx, cancel := e.cleanupTimeout(30 * time.Second)
		defer cancel()
		_, _, _ = e.cliCtx(ctx, "volume", "rm", "--recursive", "--yes", v.ref)
	})
	return v
}

// digestPrefix truncates the digest to hexChars hex characters, keeping the
// algorithm, since that is how a prefix selector is written too.
func (v *volumeLifecycle) digestPrefix(hexChars int) string {
	return v.digest[:len("b3:")+hexChars]
}

// untaggedDigest drops the algorithm, which is optional on input everywhere a
// digest is read even though nothing renders one without it.
func (v *volumeLifecycle) untaggedDigest() string {
	return strings.TrimPrefix(v.digest, "b3:")
}

// versionSelectors is every way of naming the one version Push published. All
// six resolve upstream, so a command that takes a version has to answer the
// same for each, which is what makes them worth running the whole set through.
func (v *volumeLifecycle) versionSelectors() []string {
	return []string{
		":" + v.tag,
		":head",
		"@" + v.digest,
		"@" + v.digestPrefix(12),
		"@" + v.untaggedDigest(),
		"@" + v.untaggedDigest()[:12],
	}
}

// writeVolumeTree materializes the source tree and returns its directory.
func writeVolumeTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for path, contents := range e2eVolumeFiles {
		full := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func (v *volumeLifecycle) Push(e *e2eEnv) {
	out := e.mustCLI("volume", "push", v.sourceDir, v.ref, "--tag", v.tag, "--output", "json")
	var result volumePushResult
	e.NoError(json.Unmarshal([]byte(out), &result))

	// The published version is addressed by digest, which is what a config.yaml
	// pins to, so the ref it reports is the ref plus a digest and nothing else.
	// The digest carries its algorithm, the one spelling used everywhere.
	base, digest, found := strings.Cut(result.VersionRef, "@")
	e.True(found, "version ref %q carries no digest", result.VersionRef)
	e.Equal(v.ref, base)
	e.Regexp(`^b3:[0-9a-f]{64}$`, digest)

	// The first version of a new volume, so head moves to it and the tag we
	// asked for is applied at commit.
	e.True(result.HeadUpdated)
	e.False(result.HeadMoveDenied)
	e.Equal([]string{v.tag}, result.TagsApplied)
	e.Equal(int64(len(e2eVolumeFiles)), result.Files)
	e.Equal(expectedVolumeBytes(), result.Bytes)
	// The three counts partition the whole. Which way they fall is not
	// asserted: dedup is namespace-wide, so a run whose content an earlier run
	// already stored legitimately reports it as existing.
	e.Positive(result.Chunks)
	e.Equal(result.Chunks,
		result.ChunksUnique+result.ChunksReused+result.ChunksExisting)

	v.versionRef, v.digest = result.VersionRef, digest
	v.files, v.bytes = result.Files, result.Bytes

	// The push cached its token, for reads of this volume to reuse.
	tokens := e.volumeCachedTokens(v.name)
	e.Equal(1, len(tokens))
	v.pushToken = tokens[0].Token
}

func (v *volumeLifecycle) Inventory(e *e2eEnv) {
	e.NotEmpty(v.digest, "Push did not record a digest")

	e.run("NamespacesIncludeOurs", func(e *e2eEnv) {
		out := e.mustCLI("volume", "ls", "--output", "json")
		var resp struct {
			Items []string `json:"items"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Contains(resp.Items, e2eVolumeNamespace)
	})

	e.run("SchemeAloneListsNamespaces", func(e *e2eEnv) {
		// What a ref built by concatenation degrades to, and it names no
		// namespace, so it lists them all.
		out := e.mustCLI("volume", "ls", "bdn:", "--output", "json")
		var resp struct {
			Items []string `json:"items"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Contains(resp.Items, e2eVolumeNamespace)
	})

	e.run("NamespaceListsOurVolume", func(e *e2eEnv) {
		out := e.mustCLI("volume", "ls", "bdn:"+e2eVolumeNamespace, "--output", "json")
		var resp struct {
			Items []struct {
				Name string `json:"name"`
				Head *struct {
					Digest string `json:"digest"`
				} `json:"head"`
			} `json:"items"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		for _, item := range resp.Items {
			if item.Name == v.name {
				e.NotNil(item.Head)
				e.Equal(v.digest, item.Head.Digest)
				return
			}
		}
		e.T.Fatalf("volume %q not in the namespace listing", v.name)
	})

	e.run("StatVolumeReportsHead", func(e *e2eEnv) {
		out := e.mustCLI("volume", "stat", v.ref, "--output", "json")
		var resp struct {
			Namespace  string `json:"namespace"`
			Name       string `json:"name"`
			VersionRef string `json:"version_ref"`
			Head       *struct {
				Digest         string `json:"digest"`
				TotalSizeBytes int64  `json:"total_size_bytes"`
			} `json:"head"`
			VersionsAlive int `json:"versions_alive"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal(e2eVolumeNamespace, resp.Namespace)
		e.Equal(v.name, resp.Name)
		// A volume names no version, so its own ref is what was passed in.
		e.Equal(v.ref, resp.VersionRef)
		e.NotNil(resp.Head)
		e.Equal(v.digest, resp.Head.Digest)
		e.Equal(v.bytes, resp.Head.TotalSizeBytes)
		e.Equal(1, resp.VersionsAlive)
	})

	e.run("VersionsHasTheOneVersion", func(e *e2eEnv) {
		out := e.mustCLI("volume", "versions", v.ref, "--output", "json")
		var resp struct {
			Versions []struct {
				Digest     string   `json:"digest"`
				VersionRef string   `json:"version_ref"`
				Lifecycle  string   `json:"lifecycle"`
				IsHead     bool     `json:"is_head"`
				Tags       []string `json:"tags"`
			} `json:"versions"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Len(resp.Versions, 1)
		version := resp.Versions[0]
		e.Equal(v.digest, version.Digest)
		// The ref this row carries is the one push reported and the one the
		// CLI renders, character for character.
		e.Equal(v.versionRef, version.VersionRef)
		e.Equal("ALIVE", version.Lifecycle)
		e.True(version.IsHead)
		e.Contains(version.Tags, v.tag)
	})

	// Every selector form addresses the same one version, so all of them
	// answer with the digest the push published, and with the same ref. A bare
	// volume ref is absent on purpose: that names the volume, which the
	// sub-test above covers.
	for _, selector := range v.versionSelectors() {
		e.run("StatVersionBy"+selector, func(e *e2eEnv) {
			out := e.mustCLI("volume", "stat", v.ref+selector, "--output", "json")
			var resp struct {
				Digest     string `json:"digest"`
				VersionRef string `json:"version_ref"`
				EntryCount *int   `json:"entry_count"`
			}
			e.NoError(json.Unmarshal([]byte(out), &resp))
			e.Equal(v.digest, resp.Digest)
			// Whichever selector went in, the ref that comes back is the
			// pinned one, spelled as the CLI spells it.
			e.Equal(v.versionRef, resp.VersionRef)
			if resp.EntryCount != nil {
				// Directories are entries too, and the push records one for
				// each, so this exceeds the file count.
				e.Greater(*resp.EntryCount, len(e2eVolumeFiles))
			}
		})
	}
	// Text output shortens the digest inside a ref, which only a whole digest
	// from the service can show, and leaves the digest field beside it alone.
	e.run("StatVersionTextShortensTheRef", func(e *e2eEnv) {
		out := e.mustCLI("volume", "stat", v.versionRef)
		e.Contains(out, v.ref+"@"+v.untaggedDigest()[:12]+"\n")
		e.NotContains(out, v.versionRef)
		e.Contains(out, v.digest+"\n")

		out = e.mustCLI("volume", "stat", v.versionRef, "--full-ref")
		e.Contains(out, v.versionRef+"\n")
	})
}

// Entries covers what a listing reads straight from the volume service rather
// than from the REST API: the manifest of one version, and one file's bytes.
func (v *volumeLifecycle) Entries(e *e2eEnv) {
	e.NotEmpty(v.digest, "Push did not record a digest")

	e.run("ChildrenOfTheRoot", func(e *e2eEnv) {
		out := e.mustCLI("volume", "ls", v.ref, "--output", "json")
		list := parseVolumeEntryList(e, out)
		// Pinned to the digest head resolved to, so the same listing can be
		// read again even after head moves.
		e.Equal(v.versionRef, list.VersionRef)
		e.Equal(map[string]string{
			"/nested":         "directory",
			"/tokenizer.json": "file",
			"/weights.bin":    "file",
		}, volumeEntryKinds(list))
	})

	e.run("ReusesThePushToken", func(e *e2eEnv) {
		// The listing above reused the push's token, whose scopes cover a
		// read, rather than exchanging its own.
		tokens := e.volumeCachedTokens(v.name)
		e.Equal(1, len(tokens))
		e.True(v.pushToken == tokens[0].Token, "reads did not reuse the push token")
	})

	// Every way of naming the same version lists the same tree, which is the
	// resolution the volume service does rather than anything local.
	for _, selector := range v.versionSelectors() {
		e.run("ChildrenOfTheVersionBy"+selector, func(e *e2eEnv) {
			out := e.mustCLI("volume", "ls", v.ref+selector, "--output", "json")
			list := parseVolumeEntryList(e, out)
			e.Equal(v.versionRef, list.VersionRef)
			e.Equal(map[string]string{
				"/nested":         "directory",
				"/tokenizer.json": "file",
				"/weights.bin":    "file",
			}, volumeEntryKinds(list))
		})
	}

	e.run("ChildrenOfASubdirectory", func(e *e2eEnv) {
		out := e.mustCLI("volume", "ls", v.ref+"/nested", "--output", "json")
		e.Equal(map[string]string{
			"/nested/config.json": "file",
			"/nested/notes":       "directory",
		}, volumeEntryKinds(parseVolumeEntryList(e, out)))
	})

	e.run("TrailingSlashAndSelectorTogether", func(e *e2eEnv) {
		// A trailing slash is accepted and means nothing, and a path composes
		// with a selector.
		out := e.mustCLI("volume", "ls", v.ref+":"+v.tag+"/nested/", "--output", "json")
		e.Equal(map[string]string{
			"/nested/config.json": "file",
			"/nested/notes":       "directory",
		}, volumeEntryKinds(parseVolumeEntryList(e, out)))
	})

	e.run("RecursiveListsEveryFile", func(e *e2eEnv) {
		out := e.mustCLI("volume", "ls", "--recursive", v.ref, "--output", "json")
		kinds := volumeEntryKinds(parseVolumeEntryList(e, out))
		for path := range e2eVolumeFiles {
			e.Equal("file", kinds["/"+path])
		}
		e.Equal("directory", kinds["/nested/notes"])
	})

	e.run("RecursiveNarrowsToASubdirectory", func(e *e2eEnv) {
		out := e.mustCLI("volume", "ls", "-R", v.ref+"/nested", "--output", "json")
		e.Equal(map[string]string{
			"/nested/config.json":  "file",
			"/nested/notes":        "directory",
			"/nested/notes/why.md": "file",
		}, volumeEntryKinds(parseVolumeEntryList(e, out)))
	})

	e.run("TextListingIsATable", func(e *e2eEnv) {
		out := e.mustCLI("volume", "ls", v.ref)
		e.Contains(out, "MODE")
		// Names are relative to what was listed, and a directory carries the
		// trailing slash rather than a size.
		e.Regexp(`nested/\s+directory\s+rwx`, out)
		// Windows has no Unix permissions, so Go reports a writable file as
		// readable and writable by everyone.
		mode := "rw-r--r--"
		if runtime.GOOS == "windows" {
			mode = "rw-rw-rw-"
		}
		e.Regexp(`weights.bin\s+file\s+`+mode, out)
	})

	e.run("StatOneFile", func(e *e2eEnv) {
		out := e.mustCLI("volume", "stat", v.ref+"/nested/notes/why.md", "--output", "json")
		var resp struct {
			VersionRef string `json:"version_ref"`
			Path       string `json:"path"`
			Kind       string `json:"kind"`
			SizeBytes  int64  `json:"size_bytes"`
			Mode       string `json:"mode"`
		}
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.Equal(v.versionRef, resp.VersionRef)
		e.Equal("/nested/notes/why.md", resp.Path)
		e.Equal("file", resp.Kind)
		e.Equal(int64(len(e2eVolumeFiles["nested/notes/why.md"])), resp.SizeBytes)
		mode := "0644"
		if runtime.GOOS == "windows" {
			mode = "0666"
		}
		e.Equal(mode, resp.Mode)
	})

	e.run("StatANamespace", func(e *e2eEnv) {
		_, stderr, err := e.cli("volume", "stat", "bdn:"+e2eVolumeNamespace)
		e.Error(err)
		e.Contains(stderr, "nothing to describe")
	})

	e.run("StatAMissingPath", func(e *e2eEnv) {
		_, stderr, err := e.cli("volume", "stat", v.ref+"/nope.json")
		e.Error(err)
		e.Contains(stderr, "no entry at /nope.json")
	})

	// Every addressing form of the same file, since a selector and a path
	// compose and the path is what cannery does not parse itself. The bare
	// volume is in the list as well, which the version selectors are not.
	for _, selector := range append([]string{""}, v.versionSelectors()...) {
		e.run("CatOneFileBy"+selector, func(e *e2eEnv) {
			// Exactly the bytes and nothing else, which is what makes it
			// pipeable.
			out := e.mustCLI("volume", "cat", v.ref+selector+"/nested/config.json")
			e.Equal(e2eVolumeFiles["nested/config.json"], out)
		})
	}

	e.run("CatADirectory", func(e *e2eEnv) {
		stdout, stderr, err := e.cli("volume", "cat", v.ref+"/nested")
		e.Error(err)
		e.Contains(stderr, "only a file has bytes to write")
		e.Empty(stdout)
	})

	e.run("CatAMissingPath", func(e *e2eEnv) {
		_, _, err := e.cli("volume", "cat", v.ref+"/nope.json")
		e.Error(err)
	})
}

func (v *volumeLifecycle) Pull(e *e2eEnv) {
	e.NotEmpty(v.digest, "Push did not record a digest")

	e.run("Whole", func(e *e2eEnv) {
		destDir := filepath.Join(e.T.TempDir(), "pull")
		// The ref exactly as it was reported, fed straight back in, which is
		// what a caller pasting one out of a response does.
		out := e.mustCLI("volume", "pull", v.versionRef, destDir, "--output", "json")
		var result volumePullResult
		e.NoError(json.Unmarshal([]byte(out), &result))

		e.Equal(v.versionRef, result.VersionRef)
		e.Equal(destDir, result.DestDir)
		e.Equal(v.files, result.Files)
		e.Equal(v.bytes, result.Bytes)
		e.Equal(result.TotalFiles, result.SelectedFiles)
		e.Empty(result.Warnings)

		// What is actually on disk, which is the only thing that proves the
		// transfer rather than the counts it reported.
		e.Equal(e2eVolumeFiles, readVolumeTree(e, destDir))
	})

	e.run("Include", func(e *e2eEnv) {
		destDir := filepath.Join(e.T.TempDir(), "pull")
		// One exact file and one directory whose contents are wanted, so both
		// forms of --include are exercised in the same pull.
		out := e.mustCLI("volume", "pull", v.ref, destDir,
			"--include", "tokenizer.json", "--include", "nested/notes", "--output", "json")
		var result volumePullResult
		e.NoError(json.Unmarshal([]byte(out), &result))

		want := map[string]string{
			"tokenizer.json":      e2eVolumeFiles["tokenizer.json"],
			"nested/notes/why.md": e2eVolumeFiles["nested/notes/why.md"],
		}
		e.Equal(int64(len(want)), result.SelectedFiles)
		e.Equal(v.files, result.TotalFiles)
		e.Equal(want, readVolumeTree(e, destDir))
	})

	e.run("SubtreeStripped", func(e *e2eEnv) {
		destDir := filepath.Join(e.T.TempDir(), "pull")
		// The ref's own path narrows the pull, and --strip-prefix drops it, so
		// the subtree lands at the destination root.
		e.mustCLI("volume", "pull", v.ref+"/nested/notes", destDir, "--strip-prefix")
		e.Equal(map[string]string{
			"why.md": e2eVolumeFiles["nested/notes/why.md"],
		}, readVolumeTree(e, destDir))
	})

	e.run("ByShorthandDigest", func(e *e2eEnv) {
		destDir := filepath.Join(e.T.TempDir(), "pull")
		// A digest written the short way, which is the form a shorthand
		// rendering prints and the only one a pull has not been given yet.
		out := e.mustCLI("volume", "pull", v.ref+"@"+v.untaggedDigest()[:12], destDir,
			"--include", "tokenizer.json", "--output", "json")
		var result volumePullResult
		e.NoError(json.Unmarshal([]byte(out), &result))
		// Whichever way it was addressed, the version it resolved to is
		// reported whole.
		e.Equal(v.versionRef, result.VersionRef)
		e.Equal(map[string]string{
			"tokenizer.json": e2eVolumeFiles["tokenizer.json"],
		}, readVolumeTree(e, destDir))
	})
}

func (v *volumeLifecycle) Repush(e *e2eEnv) {
	e.NotEmpty(v.digest, "Push did not record a digest")

	// The same tree from the same directory, so the source URI the library
	// derives is the same too and this is the identical version rather than a
	// new one that happens to hold the same files. The tag is written on the
	// ref rather than passed to --tag, which is the other way to ask for one.
	out := e.mustCLI("volume", "push", v.sourceDir, v.ref+":"+v.tag+"-again", "--output", "json")
	var result volumePushResult
	e.NoError(json.Unmarshal([]byte(out), &result))

	e.Equal(v.versionRef, result.VersionRef)
	e.Equal([]string{v.tag + "-again"}, result.TagsApplied)
	// Nothing had to move, because head already pointed here.
	e.False(result.HeadUpdated)
	// The volume already holds every chunk, so none is uploaded as new: they
	// are either recognized locally against the previous version or offered
	// and found to be present.
	e.Zero(result.ChunksUnique)
	e.Positive(result.ChunksReused + result.ChunksExisting)

	// Still one version, since a repush of an unchanged tree publishes no new one.
	list := e.mustCLI("volume", "versions", v.ref, "--output", "json")
	var versions struct {
		Versions []struct {
			Digest string `json:"digest"`
		} `json:"versions"`
	}
	e.NoError(json.Unmarshal([]byte(list), &versions))
	e.Len(versions.Versions, 1)
}

// Expiration sets and clears the volume's expiration time and reads each back
// through stat. It runs before Delete, so the version counts Delete asserts
// are untouched.
func (v *volumeLifecycle) Expiration(e *e2eEnv) {
	e.step("setting the expiration time of %s", v.ref)
	// The API requires a future time.
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	result := v.update(e, "--expires-at", deadline.Format(time.RFC3339))
	e.NotNil(result.ExpiresAt)
	expiresAt, err := time.Parse(time.RFC3339, *result.ExpiresAt)
	e.NoError(err)
	e.True(expiresAt.Equal(deadline), "update reported %s, sent %s", *result.ExpiresAt, deadline)

	listed := v.statExpiresAt(e)
	e.NotNil(listed)
	listedAt, err := time.Parse(time.RFC3339, *listed)
	e.NoError(err)
	e.True(listedAt.Equal(expiresAt), "stat reports %s, update reported %s", *listed, *result.ExpiresAt)

	e.step("clearing the expiration time of %s", v.ref)
	result = v.update(e, "--clear-expires-at")
	e.Nil(result.ExpiresAt)
	e.Nil(v.statExpiresAt(e))
}

// update runs `volume update` on the lifecycle volume and decodes its JSON.
func (v *volumeLifecycle) update(e *e2eEnv, args ...string) volumeUpdateResult {
	out := e.mustCLI(append([]string{"volume", "update", v.ref, "--yes", "--output", "json"}, args...)...)
	var result volumeUpdateResult
	e.NoError(json.Unmarshal([]byte(out), &result))
	return result
}

// statExpiresAt reads the volume's own expires_at through `volume stat`.
func (v *volumeLifecycle) statExpiresAt(e *e2eEnv) *string {
	out := e.mustCLI("volume", "stat", v.ref, "--output", "json")
	var volume struct {
		ExpiresAt *string `json:"expires_at"`
	}
	e.NoError(json.Unmarshal([]byte(out), &volume))
	return volume.ExpiresAt
}

func (v *volumeLifecycle) Delete(e *e2eEnv) {
	e.NotEmpty(v.digest, "Push did not record a digest")

	// A mutating route resolves a selector the way a read does, so each round
	// runs against both spellings: the ref the reads reported, and the short
	// bare digest a shorthand rendering prints. Each round ends where it
	// started, which is what lets the next one run and leaves one live version
	// for the whole-volume delete below.
	for _, addressed := range []struct{ name, ref string }{
		{name: "AsReported", ref: v.versionRef},
		{name: "ByShorthandDigest", ref: v.ref + "@" + v.untaggedDigest()[:12]},
	} {
		e.run("Version"+addressed.name, func(e *e2eEnv) {
			var result struct {
				Digest      string `json:"digest"`
				VersionRef  string `json:"version_ref"`
				Lifecycle   string `json:"lifecycle"`
				DeleteAfter string `json:"delete_after"`
			}
			out := e.mustCLI("volume", "rm", "--yes", addressed.ref, "--output", "json")
			e.NoError(json.Unmarshal([]byte(out), &result))
			e.Equal(v.digest, result.Digest)
			// However it was addressed, what comes back names the version whole.
			e.Equal(v.versionRef, result.VersionRef)
			e.Equal("TOMBSTONED", result.Lifecycle)
			e.NotEmpty(result.DeleteAfter)

			e.run("TombstonedIsHiddenUnlessAsked", func(e *e2eEnv) {
				type versionList struct {
					Versions []struct {
						Digest    string `json:"digest"`
						Lifecycle string `json:"lifecycle"`
					} `json:"versions"`
				}
				var hidden versionList
				e.NoError(json.Unmarshal(
					[]byte(e.mustCLI("volume", "versions", v.ref, "--output", "json")), &hidden))
				e.Empty(hidden.Versions)

				var shown versionList
				e.NoError(json.Unmarshal(
					[]byte(e.mustCLI("volume", "versions", v.ref, "--include-tombstoned", "--output", "json")),
					&shown))
				e.Len(shown.Versions, 1)
				e.Equal("TOMBSTONED", shown.Versions[0].Lifecycle)
			})

			e.run("Restore", func(e *e2eEnv) {
				out := e.mustCLI("volume", "restore", addressed.ref, "--output", "json")
				e.NoError(json.Unmarshal([]byte(out), &result))
				e.Equal(v.digest, result.Digest)
				e.Equal(v.versionRef, result.VersionRef)
				e.Equal("ALIVE", result.Lifecycle)
			})
		})
	}

	e.run("WholeVolume", func(e *e2eEnv) {
		out := e.mustCLI("volume", "rm", "--recursive", "--yes", v.ref, "--output", "json")
		var result struct {
			VersionsDeleted int `json:"versions_deleted"`
		}
		e.NoError(json.Unmarshal([]byte(out), &result))
		e.Equal(1, result.VersionsDeleted)
	})
}

// parseVolumeEntryList decodes a `volume ls` entry listing.
func parseVolumeEntryList(e *e2eEnv, out string) volumeEntryList {
	e.T.Helper()
	var list volumeEntryList
	e.NoError(json.Unmarshal([]byte(out), &list))
	return list
}

// volumeEntryKinds reduces a listing to path-to-kind, which is what a listing
// assertion is about; sizes and modes are asserted where one entry is read.
func volumeEntryKinds(list volumeEntryList) map[string]string {
	kinds := make(map[string]string, len(list.Items))
	for _, item := range list.Items {
		kinds[item.Path] = item.Kind
	}
	return kinds
}

// expectedVolumeBytes totals the source tree, which is what the push reports
// and the pull writes back.
func expectedVolumeBytes() int64 {
	var total int64
	for _, contents := range e2eVolumeFiles {
		total += int64(len(contents))
	}
	return total
}

// readVolumeTree reads every file under dir into a slash-keyed map, so a
// pulled tree can be compared against the one that was pushed.
func readVolumeTree(e *e2eEnv, dir string) map[string]string {
	e.T.Helper()
	got := map[string]string{}
	e.NoError(filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		got[filepath.ToSlash(relative)] = string(contents)
		return nil
	}))
	return got
}

// volumeToken is the part of a volume token the CLI caches that the tests
// read.
type volumeToken struct {
	Namespace string `json:"namespace"`
	Volume    string `json:"volume"`
	Token     string `json:"token"`
}

// volumeCachedTokens returns the volume tokens the CLI has cached for the
// named volume in the e2e namespace. The config dir is this test's own and
// keeps its secrets in files, so every token in it is one this test's CLI runs
// cached. The file maps each cache scope to its tokens.
func (e *e2eEnv) volumeCachedTokens(volume string) []volumeToken {
	e.T.Helper()
	data, err := os.ReadFile(filepath.Join(e.configDir, "auth.volume.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	e.NoError(err)
	var scopes map[string][]volumeToken
	e.NoError(json.Unmarshal(data, &scopes))
	var tokens []volumeToken
	for _, scoped := range scopes {
		for _, token := range scoped {
			if token.Namespace == e2eVolumeNamespace && token.Volume == volume {
				tokens = append(tokens, token)
			}
		}
	}
	return tokens
}
