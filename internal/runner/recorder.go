package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/policy"
)

// The flight recorder (LUCY-OPS-004): every line a run's program writes, its harness's protocol
// included, redacted before it is written, in a file of the run's own, so lucy replay can show the
// session as it happened. It keeps at most RecorderMax bytes of each run and the last RecorderKeep
// of runs; it lives in lucy's state directory, never in a backup, and holds no credential: the work
// never has one, and each line goes through policy.Redact first.

// RecorderMax bounds one run's recording; past it the recorder notes the truncation and stops.
const RecorderMax = 16 << 20

// recorderMax is RecorderMax; a variable so tests can fill a recording quickly.
var recorderMax int64 = RecorderMax

// RecorderKeep is how long recordings are kept.
const RecorderKeep = 14 * 24 * time.Hour

// Record is one line of a recording, as it is stored, JSON, one per line.
type Record struct {
	Time      time.Time `json:"t"`
	Stream    string    `json:"s,omitempty"` // "out" or "err"
	Line      string    `json:"l,omitempty"` // redacted
	Truncated bool      `json:"truncated,omitempty"`
}

// RecordingPath is where run's recording is, in dir: <org>/<run>.jsonl.
func RecordingPath(dir, org, run string) string {
	return filepath.Join(dir, org, run+".jsonl")
}

// flightRecorder writes one run's recording.
type flightRecorder struct {
	mu        sync.Mutex
	f         *os.File
	written   int64
	truncated bool
	now       func() time.Time
}

// newRecorder opens run's recording in dir, 0600 in 0700 directories, after pruning recordings
// older than RecorderKeep through a path guard with dir as its only root; a pruning error is logged
// and the recording still opened. It refuses an org or run that is not a plain name. A recording
// that is already there is appended to, within the same RecorderMax, unless it was truncated.
func newRecorder(dir, home, org, run string, now func() time.Time, log *slog.Logger) (*flightRecorder, error) {
	if !validName(org) || !validName(run) {
		return nil, fmt.Errorf("runner: recorder: %q/%q is not a run's name", org, run)
	}
	if err := os.MkdirAll(filepath.Join(dir, org), 0o700); err != nil {
		return nil, err
	}
	if err := pruneRecordings(dir, home, now()); err != nil {
		log.Warn("runner: could not prune old flight recordings", "dir", dir, "err", err)
	}
	f, err := os.OpenFile(RecordingPath(dir, org, run), os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600) // #nosec G304 -- the run's own recording, in the recorder directory, named from checked names
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close() // never written
		return nil, err
	}
	return &flightRecorder{f: f, written: fi.Size(), truncated: endsTruncated(f, fi.Size()), now: now}, nil
}

// endsTruncated reports whether the recording f, size bytes long, ends with the truncation marker.
func endsTruncated(f *os.File, size int64) bool {
	tail := make([]byte, min(size, 512))
	if _, err := f.ReadAt(tail, size-int64(len(tail))); err != nil {
		return false
	}
	tail = bytes.TrimRight(tail, "\n")
	var last Record
	return json.Unmarshal(tail[bytes.LastIndexByte(tail, '\n')+1:], &last) == nil && last.Truncated
}

func validName(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\`) && !strings.HasPrefix(s, ".") && len(s) <= 256
}

// writer is an io.Writer that records what is written to it as lines of stream.
func (r *flightRecorder) writer(stream string) *recordLines {
	return &recordLines{r: r, stream: stream}
}

// record writes one line, redacted, unless the recording is full.
func (r *flightRecorder) record(stream, line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.truncated || r.f == nil {
		return
	}
	b, err := json.Marshal(Record{Time: r.now().UTC(), Stream: stream, Line: policy.Redact(line)})
	if err != nil {
		return
	}
	b = append(b, '\n')
	if r.written+int64(len(b)) > recorderMax {
		r.truncated = true
		end, _ := json.Marshal(Record{Time: r.now().UTC(), Truncated: true})
		_, _ = r.f.Write(append(end, '\n')) // best effort: the recording is full
		return
	}
	if n, err := r.f.Write(b); err == nil {
		r.written += int64(n)
	}
}

// close ends the recording.
func (r *flightRecorder) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f != nil {
		_ = r.f.Close() // every line was written as it came
		r.f = nil
	}
}

// recordLines splits what is written into lines for its recorder.
type recordLines struct {
	r       *flightRecorder
	stream  string
	mu      sync.Mutex
	partial []byte
}

func (w *recordLines) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.partial = append(w.partial, b...)
	for {
		i := bytes.IndexByte(w.partial, '\n')
		if i < 0 {
			if len(w.partial) >= maxLineBytes {
				w.r.record(w.stream, string(w.partial[:maxLineBytes]))
				w.partial = w.partial[maxLineBytes:]
				continue
			}
			return len(b), nil
		}
		w.r.record(w.stream, strings.TrimSuffix(string(w.partial[:i]), "\r"))
		w.partial = w.partial[i+1:]
	}
}

// flush records the last line, which had no newline, once the program has exited.
func (w *recordLines) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.partial) > 0 {
		w.r.record(w.stream, strings.TrimSuffix(string(w.partial), "\r"))
		w.partial = nil
	}
}

// pruneRecordings removes recordings last written more than RecorderKeep before now, through a path
// guard with dir as its only root; only <org>/<run>.jsonl files are considered.
func pruneRecordings(dir, home string, now time.Time) error {
	g, err := pathguard.New(home, pathguard.Root{Kind: pathguard.Scratch, Path: dir})
	if err != nil {
		return err
	}
	root := g.Roots()[0].Path
	orgs, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	var errs []error
	for _, o := range orgs {
		if !o.IsDir() || o.Type()&fs.ModeSymlink != 0 {
			continue
		}
		files, err := os.ReadDir(filepath.Join(root, o.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, f := range files {
			if !f.Type().IsRegular() || filepath.Ext(f.Name()) != ".jsonl" {
				continue
			}
			info, err := f.Info()
			if err != nil || now.Sub(info.ModTime()) <= RecorderKeep {
				continue
			}
			if err := g.RemoveAll(filepath.Join(root, o.Name(), f.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
