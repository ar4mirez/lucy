package spec

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Limits on one config directory.
const (
	MaxFiles      = 1024     // config files in one directory tree
	MaxTotalBytes = 16 << 20 // their total size
	MaxDirDepth   = 8        // directory levels below the root
)

// ErrLoad wraps errors that stop a directory from being loaded at all.
var ErrLoad = errors.New("spec: cannot load config")

// Set is the outcome of loading one directory: a result per document, plus one per file nothing
// could be read from, in path order.
type Set struct {
	Dir     string   `json:"dir"`
	Results []Result `json:"results"`
}

// Admitted returns the resources that passed, in path order.
func (s Set) Admitted() []Resource {
	var out []Resource
	for _, r := range s.Results {
		if r.Resource != nil {
			out = append(out, *r.Resource)
		}
	}
	return out
}

// Invalid counts the results that were refused.
func (s Set) Invalid() int {
	n := 0
	for _, r := range s.Results {
		if !r.Valid() {
			n++
		}
	}
	return n
}

// IsConfigFile reports whether lucy reads a file name as config: .yaml, .yml or .json, not hidden.
func IsConfigFile(name string) bool {
	if strings.HasPrefix(name, ".") {
		return false
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".yaml", ".yml", ".json":
		return true
	}
	return false
}

// LoadDir reads every config file under dir and admits each document in it (Admit). Hidden files
// and directories are skipped, as are files that are not .yaml, .yml or .json. Symlinks are never
// followed below dir: a symlinked config file is refused, so config cannot be pulled in from
// outside the directory. dir itself may be a symlink. Problems with single files or documents are results, not errors; the error is for a
// directory that cannot be read or exceeds the limits.
//
// Duplicate resources (the same namespace, kind and name) are all refused but the first.
func LoadDir(dir string) (Set, error) {
	return loadDir(dir, "", nil)
}

// LoadDirWith loads dir as LoadDir does, as if it also held a file at rel (a slash-separated path
// below dir) with data: the checks lucy config validate runs, on the directory a new file would
// join, with nothing written. The file's results carry rel as their source and come after every
// file on disk, so a resource it repeats is the one refused as a duplicate. rel must be a clean
// relative path to a config file; the caller checks that dir does not hold it yet.
func LoadDirWith(dir, rel string, data []byte) (Set, error) {
	if rel == "" || path.Clean(rel) != rel || !filepath.IsLocal(filepath.FromSlash(rel)) || !IsConfigFile(path.Base(rel)) {
		return Set{Dir: dir}, fmt.Errorf("%w: %q is not a config file below the directory", ErrLoad, rel)
	}
	return loadDir(dir, rel, data)
}

func loadDir(dir, extraRel string, extra []byte) (Set, error) {
	set := Set{Dir: dir}
	fi, err := os.Stat(dir)
	if err != nil {
		return set, fmt.Errorf("%w: %w", ErrLoad, err)
	}
	if !fi.IsDir() {
		return set, fmt.Errorf("%w: %s is not a directory", ErrLoad, dir)
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return set, fmt.Errorf("%w: %w", ErrLoad, err)
	}
	files, total := 0, int64(0)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if err != nil {
			if p == root {
				return err
			}
			set.Results = append(set.Results, fileProblem(rel, ReasonUnreadable, clip(err.Error())))
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if p == root {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if rel == ResourcePolicyFile {
				set.Results = append(set.Results, fileProblem(rel, ReasonUnreadable, "the resource policy must be a regular file"))
				return fs.SkipDir
			}
			if strings.HasPrefix(name, ".") {
				return fs.SkipDir
			}
			if strings.Count(rel, "/")+1 > MaxDirDepth {
				set.Results = append(set.Results, fileProblem(rel, ReasonTooLarge, fmt.Sprintf("more than %d directory levels below the config directory", MaxDirDepth)))
				return fs.SkipDir
			}
			return nil
		}
		if !IsConfigFile(name) {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			set.Results = append(set.Results, fileProblem(rel, ReasonSymlink, "symlinks are not followed; copy the file into the config directory"))
			return nil
		}
		if !d.Type().IsRegular() {
			set.Results = append(set.Results, fileProblem(rel, ReasonUnreadable, "not a regular file"))
			return nil
		}
		files++
		if files > MaxFiles {
			return fmt.Errorf("%w: more than %d config files under %s", ErrLoad, MaxFiles, dir)
		}
		data, err := readCapped(p)
		if err != nil {
			reason := ReasonUnreadable
			if errors.Is(err, errTooLarge) {
				reason = ReasonTooLarge
			}
			set.Results = append(set.Results, fileProblem(rel, reason, clip(err.Error())))
			return nil
		}
		total += int64(len(data))
		if total > MaxTotalBytes {
			return fmt.Errorf("%w: config files under %s exceed %d bytes in total", ErrLoad, dir, MaxTotalBytes)
		}
		set.Results = append(set.Results, LoadFile(rel, data)...)
		return nil
	})
	if err != nil {
		if !errors.Is(err, ErrLoad) {
			err = fmt.Errorf("%w: %w", ErrLoad, err)
		}
		return set, err
	}
	if extraRel != "" {
		if files+1 > MaxFiles {
			return set, fmt.Errorf("%w: more than %d config files under %s", ErrLoad, MaxFiles, dir)
		}
		if total+int64(len(extra)) > MaxTotalBytes {
			return set, fmt.Errorf("%w: config files under %s exceed %d bytes in total", ErrLoad, dir, MaxTotalBytes)
		}
		set.Results = append(set.Results, LoadFile(extraRel, extra)...)
	}
	markResourcePolicy(set.Results)
	markDuplicates(set.Results)
	markReadiness(set.Results)
	markOverrides(set.Results)
	sortResults(set.Results)
	return set, nil
}

// LoadFile admits every document in one file's contents; name is how results name the file.
func LoadFile(name string, data []byte) []Result {
	docs, err := Decode(data)
	if err != nil {
		reason := ReasonDecodeError
		if len(data) > MaxFileBytes {
			reason = ReasonTooLarge
		}
		return []Result{fileProblem(name, reason, strings.TrimPrefix(err.Error(), "spec: "))}
	}
	if len(docs) == 0 {
		return []Result{fileProblem(name, ReasonNotAnObject, "the file holds no resource")}
	}
	out := make([]Result, 0, len(docs))
	for i, doc := range docs {
		out = append(out, Admit(doc, Source{File: name, Doc: i + 1}))
	}
	return out
}

func fileProblem(file, reason, message string) Result {
	r := Result{Source: Source{File: file}}
	r.refuse(reason, message)
	return r
}

var errTooLarge = errors.New("too large")

// readCapped reads a regular file of at most MaxFileBytes, refusing it if it changed into a
// symlink or something else since the walk saw it.
func readCapped(p string) ([]byte, error) {
	f, err := os.Open(p) // #nosec G304 -- reading the owner's config tree is the point; the walk refuses symlinks and caps sizes
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	lfi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(fi, lfi) {
		return nil, errors.New("not a regular file")
	}
	if fi.Size() > MaxFileBytes {
		return nil, fmt.Errorf("%w: %d bytes; the limit is %d", errTooLarge, fi.Size(), MaxFileBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileBytes {
		return nil, fmt.Errorf("%w: more than %d bytes", errTooLarge, MaxFileBytes)
	}
	return data, nil
}

// markDuplicates refuses every admitted resource whose identity an earlier one (in walk order)
// already has.
func markDuplicates(rs []Result) {
	first := map[string]Source{}
	for i := range rs {
		r := &rs[i]
		if r.Resource == nil {
			continue
		}
		id := r.Resource.ID()
		if src, seen := first[id]; seen {
			r.refuse(ReasonDuplicate, fmt.Sprintf("%s %s/%s is already defined in %s", r.Kind, r.Namespace, r.Name, src))
			continue
		}
		first[id] = r.Source
	}
}

// ResourcePolicyFile is reserved so a decode error cannot silently erase dispatch limits.
const ResourcePolicyFile = "resource-policy.yaml"

// markResourcePolicy binds the machine-wide policy to its reserved file. A policy is required to
// be a single document there, so even missing or unreadable identity is an invalid policy.
func markResourcePolicy(results []Result) {
	count := 0
	for _, result := range results {
		if result.Source.File == ResourcePolicyFile {
			count++
		}
	}
	for i := range results {
		result := &results[i]
		if result.Source.File == ResourcePolicyFile && (count != 1 || result.Kind != "ResourcePolicy") && result.Valid() {
			result.refuse(ReasonSchemaViolation, "resource-policy.yaml must hold one ResourcePolicy")
		}
		if result.Kind == "ResourcePolicy" && result.Source.File != ResourcePolicyFile && result.Valid() {
			result.refuse(ReasonSchemaViolation, "put ResourcePolicy in resource-policy.yaml at the config root")
		}
	}
}
