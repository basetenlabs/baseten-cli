package cmd

import (
	"context"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awscreds "github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/basetenlabs/baseten-cli/cmd"
	"github.com/basetenlabs/baseten-go/client"
	"github.com/klauspost/compress/zstd"
	"github.com/zeebo/blake3"
)

func init() {
	Register("volume cat", commandVolumeCat)
	Register("volume push", commandVolumePush)
	Register("volume pull", commandVolumePull)
}

func commandVolumeCat(ctx *CommandContext, flags *cmd.VolumeCatFlags) error {
	// A file's bytes are whatever the volume holds, so there is nothing to
	// render as JSON and nothing for --jq to read. Refused rather than
	// ignored, since the alternative is a pipe fed something that is not JSON.
	if ctx.JSON {
		return cmd.NewErrUsagef("this command writes a file's bytes, which have no JSON form")
	}
	ref, err := volumeParseRef(ctx.Args[0])
	if err != nil {
		return err
	}
	if ref.Level() != client.VolumeRefLevelPath || ref.Path == "/" {
		return cmd.NewErrUsagef(
			"ref %s names no file to write; add the path of a file within the version, "+
				"as in '%s/config.json'", ref, ref)
	}
	transfer, err := ctx.NewVolumeTransfer()
	if err != nil {
		return err
	}

	// No progress reporter: this writes bytes to stdout to be piped, so
	// stderr stays as quiet as the unix namesake.
	written := false
	_, err = transfer.PullVolume(ctx, client.PullVolumeOptions{
		Ref:     ref,
		Hosting: volumeHosting(flags.VolumeHostingFlags),
		EntryHandler: func(_ context.Context, entry client.VolumePulledEntry) error {
			switch {
			// A pull is also handed the directories leading to what it
			// selected, so a destination tree can be given their recorded
			// modes. There is no destination here, so they are passed over.
			case strings.HasPrefix(ref.Path, entry.Path+"/"):
				return nil
			// What is left is the entry at the path and whatever lies under
			// it, so anything but an exact match means the path named a
			// directory. Judged on the path rather than the kind, which also
			// covers a directory no record describes.
			case entry.Path != ref.Path:
				return fmt.Errorf("%s names a directory, which holds %s", ref, entry.Path)
			case entry.Kind != client.VolumeEntryKindFile:
				return fmt.Errorf("%s is a %s, and only a file has bytes to write", ref, entry.Kind)
			case written:
				// One ref, one file: a version describing the same path twice
				// would otherwise be written out as the two concatenated.
				return fmt.Errorf("%s is described more than once by the version", ref)
			}
			written = true
			_, err := io.Copy(ctx.Stdout, entry.Reader)
			return err
		},
		Hasher:      volumeHasher,
		Store:       &volumeObjectStore{ctx: ctx},
		Concurrency: volumeConcurrency(flags.VolumeTransferFlags, 0),
	})
	if err != nil {
		return fmt.Errorf("reading %s: %w", ref, err)
	}
	return nil
}

func commandVolumePush(ctx *CommandContext, flags *cmd.VolumePushFlags) error {
	dir := ctx.Args[0]
	ref, err := volumeParseRef(ctx.Args[1])
	if err != nil {
		return err
	}
	// A tag is the one selector a push can honor, since a push writes tags
	// rather than reading them. A digest or a path names something a new
	// version cannot be.
	if ref.Volume == "" || ref.Digest != "" || ref.Path != "" {
		return cmd.NewErrUsagef(
			"ref %s names a %s, and a push publishes a whole tree as a new version of a volume; "+
				"write 'bdn:%s/%s', optionally with a tag to apply to what it publishes",
			ref, ref.Level(), ref.Namespace, ref.Volume)
	}
	// Taken off the ref and applied like any other tag, so writing one here
	// and passing --tag as well applies both.
	tags := flags.Tags
	if ref.Tag != "" {
		tags = append(append([]string(nil), tags...), ref.Tag)
		ref.Tag = ""
	}
	for _, tag := range tags {
		if tag == "head" {
			return cmd.NewErrUsagef("tag %q is reserved; omit --tag head or :head from the ref. A push already attempts to update the volume's default version", tag)
		}
	}
	transfer, err := ctx.NewVolumeTransfer()
	if err != nil {
		return err
	}

	ctx.Logf("Pushing %s to volume %s...\n", dir, ref)
	progress, stopProgress := volumeProgressLogger(ctx)
	defer stopProgress()
	started := ctx.Now()
	result, err := transfer.PushVolume(ctx, client.PushVolumeOptions{
		Ref:       ref,
		Hosting:   volumeHosting(flags.VolumeHostingFlags),
		SourceDir: dir,
		SourceURI: flags.SourceURI,
		Tags:      tags,
		Hasher:    volumeHasher,
		// Supplied so the push can read the volume's previous version and
		// skip uploading content it already holds.
		Store:       &volumeObjectStore{ctx: ctx},
		Progress:    progress,
		Concurrency: volumeConcurrency(flags.VolumeTransferFlags, flags.FileJobs),
	})
	elapsed := ctx.Now().Sub(started)
	transferDuration := stopProgress()
	if err != nil {
		var volumeErr *client.VolumeError
		if errors.As(err, &volumeErr) && volumeErr.Reason == client.VolumeErrorReasonCASConflict {
			// Do not wrap the service error: its code and storage details must
			// not leak into either the text message or JSON error metadata.
			return cmd.NewErrGeneric(fmt.Errorf("pushing %s: this volume was updated before your push could finish; please push again", ref))
		}
		return fmt.Errorf("pushing %s: %w", ref, err)
	}

	if result.HeadMoveDenied {
		ctx.LogLine(
			"The credential could not move head, so refs without a tag still resolve to the previous version.")
	}
	if ctx.JSON {
		ctx.OutputJSON(cmd.VolumePushResult{
			DurationSeconds:       elapsed.Seconds(),
			AverageBytesPerSecond: volumeTransferRate(result.TransferredBytes, transferDuration),
			VersionRef:            result.VersionRef.String(),
			Sequence:              result.Sequence,
			HeadUpdated:           result.HeadUpdated,
			HeadMoveDenied:        result.HeadMoveDenied,
			TagsApplied:           normalizeJSONSlice(result.TagsApplied),
			Files:                 result.Files,
			Bytes:                 result.Bytes,
			Chunks:                result.Chunks,
			ChunksUnique:          result.Unique,
			ChunksReused:          result.Reused,
			ChunksExisting:        result.Existing,
		})
		return nil
	}
	ctx.Outputf("✨ Volume %s was successfully pushed ✨\n\n", ref)
	ctx.Outputf("Ref:      %s\n", volumeRefText(result.VersionRef, flags.VolumeRefFlags))
	ctx.Outputf("Digest:   %s\n", result.VersionRef.Digest)
	ctx.Outputf("Contents: %d files, %s\n", result.Files, formatBytes(result.Bytes))
	ctx.Outputf("Uploaded: %d of %d chunks\n", result.Unique, result.Chunks)
	ctx.Outputf("Bandwidth: %s/s\n", formatBytes(int64(volumeTransferRate(result.TransferredBytes, transferDuration))))
	ctx.Outputf("Total time: %s\n", elapsed.Round(time.Millisecond))
	if len(result.TagsApplied) > 0 {
		ctx.Outputf("Tags:     %s\n", volumeJoin(result.TagsApplied))
	}
	return nil
}

func commandVolumePull(ctx *CommandContext, flags *cmd.VolumePullFlags) error {
	ref, err := volumeParseRef(ctx.Args[0])
	if err != nil {
		return err
	}
	dir := ctx.Args[1]
	if flags.StripPrefix && (ref.Path == "" || ref.Path == "/") {
		return cmd.NewErrUsagef("--strip-prefix requires a path in the volume ref; provide a directory path or omit --strip-prefix")
	}
	if ref.Level() == client.VolumeRefLevelNamespace {
		return cmd.NewErrUsagef(
			"ref %s names a namespace, and there is no tree to download; name a volume, "+
				"a version, or a path within one", ref)
	}
	result, elapsed, transferDuration, err := volumePull(ctx, client.PullVolumeOptions{
		Ref:          ref,
		Hosting:      volumeHosting(flags.VolumeHostingFlags),
		DestDir:      dir,
		Overwrite:    flags.Overwrite,
		Include:      flags.Include,
		Restart:      flags.Restart,
		StripRefPath: flags.StripPrefix,
		Concurrency:  volumeConcurrency(flags.VolumeTransferFlags, 0),
	})
	if err != nil {
		return err
	}

	// Containment findings a volume published before the containment rule can
	// carry. Reported rather than swallowed, since they describe what was
	// written to disk.
	warnings := make([]string, 0, len(result.Warnings))
	for _, warning := range result.Warnings {
		warnings = append(warnings, warning.String())
	}
	if ctx.JSON {
		ctx.OutputJSON(cmd.VolumePullResult{
			DurationSeconds:       elapsed.Seconds(),
			AverageBytesPerSecond: volumeTransferRate(result.TransferredBytes, transferDuration),
			VersionRef:            result.VersionRef.String(),
			DestDir:               dir,
			Files:                 result.Files,
			Bytes:                 result.Bytes,
			SelectedFiles:         result.SelectedFiles,
			TotalFiles:            result.TotalFiles,
			ChunksFetched:         result.ChunksFetched,
			ChunksReused:          result.ChunksReused,
			Warnings:              warnings,
		})
		return nil
	}
	for _, warning := range warnings {
		ctx.Warn(warning)
	}
	ctx.Outputf("✨ Volume version was successfully downloaded ✨\n\n")
	ctx.Outputf("Ref:         %s\n", volumeRefText(result.VersionRef, flags.VolumeRefFlags))
	ctx.Outputf("Digest:      %s\n", result.VersionRef.Digest)
	ctx.Outputf("Destination: %s\n", dir)
	ctx.Outputf("Written:     %d files, %s\n", result.Files, formatBytes(result.Bytes))
	ctx.Outputf("Bandwidth: %s/s\n", formatBytes(int64(volumeTransferRate(result.TransferredBytes, transferDuration))))
	ctx.Outputf("Total time:  %s\n", elapsed.Round(time.Millisecond))
	if result.SelectedFiles != result.TotalFiles {
		ctx.Outputf("Selected:    %d of %d files\n", result.SelectedFiles, result.TotalFiles)
	}
	return nil
}

// volumePull runs a pull with the hasher, store and progress every pull
// shares, timing it. opts carries what the caller chose: the ref, the
// destination, and how to write into it.
func volumePull(ctx *CommandContext, opts client.PullVolumeOptions) (result *client.PullVolumeResult, elapsed, transferDuration time.Duration, err error) {
	transfer, err := ctx.NewVolumeTransfer()
	if err != nil {
		return nil, 0, 0, err
	}

	ctx.Logf("Downloading %s into %s...\n", opts.Ref, opts.DestDir)
	progress, stopProgress := volumeProgressLogger(ctx)
	defer stopProgress()
	opts.Hasher = volumeHasher
	opts.Store = &volumeObjectStore{ctx: ctx}
	opts.Progress = progress
	started := ctx.Now()
	result, err = transfer.PullVolume(ctx, opts)
	elapsed = ctx.Now().Sub(started)
	transferDuration = stopProgress()
	if err != nil {
		// The SDK exposes no typed error for a non-empty destination. Match
		// its specific diagnostic until it provides one, without rewriting
		// arbitrary occurrences of option names in paths or other errors.
		const overwriteHint = " is not empty; set Overwrite to write into it"
		if strings.HasSuffix(err.Error(), overwriteHint) {
			return nil, 0, 0, cmd.NewErrGeneric(fmt.Errorf("downloading %s: %s is not empty; use --overwrite to write into it, or choose an empty directory", opts.Ref, strings.TrimSuffix(err.Error(), overwriteHint)))
		}
		return nil, 0, 0, fmt.Errorf("downloading %s: %w", opts.Ref, err)
	}
	return result, elapsed, transferDuration, nil
}

// volumeHasher is the hash the content addressing is defined in terms of: an
// unkeyed BLAKE3 with a 32-byte digest. Checked against the published test
// vectors before a transfer starts, so a wrong one fails rather than
// producing a volume nothing else can read.
func volumeHasher() hash.Hash {
	return blake3.New()
}

// volumeConcurrency translates the transfer flags. Zero stays zero: each
// limit has its own meaning for it, documented on the options, and none of
// them is "no limit".
func volumeConcurrency(flags cmd.VolumeTransferFlags, fileJobs int) client.VolumeConcurrencyOptions {
	return client.VolumeConcurrencyOptions{
		FileJobs:         fileJobs,
		ChunkOperations:  flags.ChunkOperations,
		MaxBytesInFlight: int64(flags.MaxInFlightMiB) * 1024 * 1024,
	}
}

// volumeProgressInterval bounds output while retaining the latest counters.
const volumeProgressInterval = 2 * time.Second

// volumeTransferRate measures observed chunk payload per second. A missing or
// zero duration has no meaningful rate and is reported as zero.
func volumeTransferRate(bytes int64, elapsed time.Duration) float64 {
	if bytes <= 0 || elapsed <= 0 {
		return 0
	}
	return float64(bytes) / elapsed.Seconds()
}

// volumeProgressLogger reports recent payload rates and retains the duration
// of the upload/download phase for the completion average. Ticks refresh a
// stalled rate even without new counters. Shutdown joins the output worker.
func volumeProgressLogger(ctx *CommandContext) (func(client.VolumeProgress), func() time.Duration) {
	ticks, stopTicker := ctx.NewTicker(volumeProgressInterval)
	var mu sync.Mutex
	var latest, printed client.VolumeProgress
	var have, dirty bool
	var phaseStart, sampleTime time.Time
	var sampleBytes int64
	var duration time.Duration
	var printedRate float64
	transferring := func() bool {
		return have && (latest.Phase == client.VolumePhaseUpload || latest.Phase == client.VolumePhaseDownload)
	}
	flush := func(now time.Time, periodic bool) {
		rate := float64(0)
		active := transferring()
		if active {
			rate = volumeTransferRate(latest.TransferredBytes-sampleBytes, now.Sub(sampleTime))
		}
		if !dirty && !(periodic && active && rate != printedRate) {
			return
		}
		p := latest
		suffix := ""
		if active {
			suffix = fmt.Sprintf(", %s/s", formatBytes(int64(rate)))
		}
		switch {
		case p.TotalBytes > 0:
			ctx.Logf("  %s: %d/%d files, %s/%s%s\n", p.Phase, p.Files, p.TotalFiles, formatBytes(p.Bytes), formatBytes(p.TotalBytes), suffix)
		case p.TotalFiles > 0:
			ctx.Logf("  %s: %d/%d files%s\n", p.Phase, p.Files, p.TotalFiles, suffix)
		default:
			ctx.Logf("  %s...%s\n", p.Phase, suffix)
		}
		printed, dirty, printedRate = p, false, rate
		if active {
			sampleTime, sampleBytes = now, p.TransferredBytes
		}
	}
	done, exited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		for {
			select {
			case <-ticks:
				mu.Lock()
				if have {
					flush(ctx.Now(), true)
				}
				mu.Unlock()
			case <-done:
				mu.Lock()
				if have {
					now := ctx.Now()
					if transferring() {
						duration += now.Sub(phaseStart)
					}
					flush(now, false)
				}
				mu.Unlock()
				return
			}
		}
	}()
	update := func(p client.VolumeProgress) {
		mu.Lock()
		defer mu.Unlock()
		changedPhase := !have || p.Phase != latest.Phase
		var now time.Time
		if changedPhase {
			now = ctx.Now()
			if transferring() {
				duration += now.Sub(phaseStart)
			}
			flush(now, false)
		}
		latest, have = p, true
		dirty = changedPhase || p != printed
		if changedPhase {
			phaseStart, sampleTime, sampleBytes = now, now, 0
			printedRate = 0
			flush(now, false)
		}
	}
	var once sync.Once
	stop := func() time.Duration {
		once.Do(func() { stopTicker(); close(done); <-exited })
		return duration
	}
	return update, stop
}

// volumeObjectStore reads a volume's stored objects, which is how a download
// gets its bytes, how a manifest read gets its document, and how a push reads
// the version it is deduplicating against. The volume service leases the
// credentials per request, so the S3 client is rebuilt whenever they change
// and cached in between: one transfer reads many objects under one lease.
type volumeObjectStore struct {
	ctx *CommandContext

	mu     sync.Mutex
	key    string
	client transfermanager.S3APIClient
}

func (s *volumeObjectStore) DownloadObject(
	ctx context.Context, req client.VolumeObjectDownload,
) (*client.VolumeObjectResult, error) {
	out, err := s.clientFor(req).GetObject(ctx, &s3.GetObjectInput{
		Bucket: &req.Bucket,
		Key:    &req.Key,
	})
	if err != nil {
		return nil, fmt.Errorf("reading object %s: %w", req.Key, err)
	}
	return &client.VolumeObjectResult{
		Body:        out.Body,
		ContentType: aws.ToString(out.ContentType),
		Size:        aws.ToInt64(out.ContentLength),
	}, nil
}

func (s *volumeObjectStore) Decompressor(r io.Reader) (io.ReadCloser, error) {
	decoder, err := zstd.NewReader(r)
	if err != nil {
		return nil, err
	}
	return decoder.IOReadCloser(), nil
}

func (s *volumeObjectStore) clientFor(req client.VolumeObjectDownload) transfermanager.S3APIClient {
	// Keyed on what the client is built from. The bucket is not part of it:
	// it rides on each request, and one namespace's objects can span buckets.
	key := strings.Join([]string{
		req.Endpoint, req.Region, req.Credentials.AccessKeyID, req.Credentials.SessionToken,
	}, "\x00")

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil && s.key == key {
		return s.client
	}
	cfg := aws.Config{
		Region: req.Region,
		Credentials: awscreds.NewStaticCredentialsProvider(
			req.Credentials.AccessKeyID, req.Credentials.SecretAccessKey, req.Credentials.SessionToken),
	}
	// Empty for AWS itself, where the SDK resolves the endpoint from the
	// region, and a base URL for anything else.
	if req.Endpoint != "" {
		cfg.BaseEndpoint = &req.Endpoint
	}
	s.key, s.client = key, s.ctx.newS3APIClient(cfg)
	return s.client
}
