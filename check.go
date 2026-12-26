package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
)

const hashExt = ".sha256"

// detailNotDigest marks a sidecar that holds something other than a digest. The
// file cannot match it, so it counts as a mismatch, and like any mismatch it
// is only ever replaced on request. An empty sidecar counts as missing.
const detailNotDigest = "sidecar does not hold a SHA-256 digest"

var (
	errInterrupted       = errors.New("interrupted")
	errSidecarTooBig     = errors.New("sidecar is larger than a digest could be")
	errSidecarNotRegular = errors.New("sidecar is not a regular file")
	errSidecarChanged    = errors.New("another writer changed the sidecar first")
	errFileNotRegular    = errors.New("no longer a regular file")
)

// isSHA256 decides whether a sidecar holds a digest.
//
// A sidecar's contents are untrusted input as much as a filename is. Stripping
// whitespace leaves every other control byte in place, so a .sha256 file could
// carry ESC into a mismatch detail line. Anything that is not 64 hex
// characters is not a digest: refuse it as unusable rather than comparing it,
// and never render its bytes.
func isSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// maxSidecarBytes bounds what is read from a sidecar. A SHA-256 digest is 64
// characters, so anything beyond a line or two of surrounding whitespace is
// not one, and a file that happens to be named like a sidecar should not be
// pulled into memory whole to find that out.
const maxSidecarBytes = 4096

func readSidecar(p string) (string, error) {
	// The opened handle is the subject of the type check: a path checked
	// before opening could be replaced by a FIFO that blocks the read.
	f, err := openSidecarForRead(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", errSidecarNotRegular
	}
	// One byte past the limit, so an oversized file is detected rather than
	// silently truncated into something that might parse.
	b, err := io.ReadAll(io.LimitReader(f, maxSidecarBytes+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxSidecarBytes {
		return "", errSidecarTooBig
	}
	return strings.TrimSpace(string(b)), nil
}

// progressFn is called with bytes hashed so far for the file in flight, which
// is what lets the display show progress *within* a multi-gigabyte file rather
// than a row that sits unchanged for minutes.
type progressFn func(done int64)

// hashFile computes the digest, reporting progress and honouring cancellation
// mid-file. A 50 GiB original must not have to finish before Ctrl-C is felt.
func hashFile(ctx context.Context, path string, buf []byte, prog progressFn, gate *pauseGate) (string, error) {
	// Opened without blocking and typed through the handle. A path that was a
	// file during the walk can be a FIFO by now, and a plain open of one waits
	// for a writer where no cancellation can reach it.
	//
	// Links are refused for the same reason the walk skips them. A file that
	// has become a link would otherwise be verified somewhere else.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return "", err
	} else if !fi.Mode().IsRegular() {
		return "", errFileNotRegular
	}

	h := sha256.New()
	var done int64
	for {
		select {
		case <-ctx.Done():
			return "", errInterrupted
		default:
		}
		// Checked between reads, so a pause takes hold part-way through a
		// large file instead of only at the next one. On a tree of
		// multi-gigabyte originals that is the difference between pausing now
		// and pausing in several minutes.
		if gate != nil {
			if err := gate.wait(ctx); err != nil {
				return "", errInterrupted
			}
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			done += int64(n)
			if prog != nil {
				prog(done)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// publishLocks gives each sidecar destination its own publication lock, so a
// stalled write on one volume cannot block another.
type publishLocks struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func (p *publishLocks) lockFor(key string) *sync.Mutex {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.locks == nil {
		p.locks = make(map[string]*sync.Mutex)
	}
	if p.locks[key] == nil {
		p.locks[key] = &sync.Mutex{}
	}
	return p.locks[key]
}

type checkOpts struct {
	create   bool
	force    bool
	noVerify bool
	publish  *publishLocks
}

// checkFile is the whole per-file decision, returning the verdict to print and
// count. It is pure with respect to the display: nothing here writes to the
// terminal, which is what lets the same function serve a pipe and a live view.
func checkFile(ctx context.Context, f File, opts checkOpts, buf []byte, prog progressFn, gate *pauseGate) Verdict {
	v := checkPath(ctx, f, opts, buf, prog, gate)
	if v.Recorded == "" && (v.Outcome == OutcomeMissing || v.Outcome == OutcomeMismatch) {
		v.fileState, v.sideState = stateOf(f.Path), stateOf(f.Path+hashExt)
	}
	return v
}

func checkPath(ctx context.Context, f File, opts checkOpts, buf []byte, prog progressFn, gate *pauseGate) Verdict {
	v := Verdict{Path: f.Path, Size: f.Size}
	sidecar := f.Path + hashExt

	if opts.create {
		return createPath(ctx, f, sidecar, opts, buf, prog, v, gate)
	}

	stored, err := readSidecar(sidecar)
	if err != nil {
		switch {
		case os.IsNotExist(err):
			v.Token, v.Outcome = TokenMissing, OutcomeMissing
		case errors.Is(err, errSidecarTooBig):
			v.Token, v.Outcome = TokenMismatch, OutcomeMismatch
			v.Detail = []string{detailNotDigest}
		default:
			v.Token, v.Outcome = TokenIOError, OutcomeIOError
			v.Detail = []string{"sidecar could not be read"}
			v.Err = err
		}
		return v
	}
	if stored == "" {
		v.Token, v.Outcome = TokenMissing, OutcomeMissing
		v.Detail = []string{"sidecar is empty"}
		return v
	}
	if !isSHA256(stored) {
		v.Token, v.Outcome = TokenMismatch, OutcomeMismatch
		v.Detail = []string{detailNotDigest}
		return v
	}

	current, err := hashFile(ctx, f.Path, buf, prog, gate)
	if err != nil {
		if errors.Is(err, errInterrupted) {
			return Verdict{Path: f.Path, Size: f.Size, Token: "", Outcome: OutcomeOK}
		}
		v.Token, v.Outcome = TokenIOError, OutcomeIOError
		v.Detail = []string{"file could not be read"}
		v.Err = err
		return v
	}
	if strings.EqualFold(stored, current) {
		v.Token, v.Outcome = TokenOK, OutcomeOK
		return v
	}
	v.Token, v.Outcome = TokenMismatch, OutcomeMismatch
	v.Detail = []string{"recorded " + stored, "now      " + current}
	v.Recorded, v.Computed = stored, current
	return v
}

// diskState is enough to notice that a file was rewritten. It leaves out the
// inode, which some network and FUSE volumes hand out afresh.
type diskState struct {
	exists bool
	size   int64
	mod    int64
}

func stateOf(path string) diskState {
	fi, err := os.Stat(path)
	if err != nil {
		return diskState{}
	}
	return diskState{exists: true, size: fi.Size(), mod: fi.ModTime().UnixNano()}
}

// stillApplies reports whether the file and sidecar are still the ones the
// verdict described. An action covers what was on screen: a sidecar corrected
// since, or a file replaced since, is not what was agreed to. A mismatch is
// compared by digest. A file without a recorded digest was never hashed, so
// there is only its state on disk to go by.
func stillApplies(was *Verdict, path, sidecar, current string) bool {
	if was.Recorded == "" {
		// Read again as well: a digest that arrived while the scan was looking
		// is part of the recorded state, and is still not to be overwritten.
		if body, err := readSidecar(sidecar); err == nil && isSHA256(body) {
			return false
		}
		return stateOf(path) == was.fileState && stateOf(sidecar) == was.sideState
	}
	body, err := readSidecar(sidecar)
	return err == nil && strings.EqualFold(body, was.Recorded) && strings.EqualFold(current, was.Computed)
}

// sidecarFile is the part of an open sidecar that writeDigest needs.
type sidecarFile interface {
	io.ReaderAt
	io.WriterAt
	Truncate(size int64) error
}

// writeDigest replaces a sidecar's contents, given what it held and its size.
// It writes before truncating: the other order empties the file first, so a
// write that then failed destroyed the old digest without recording a new one.
// Either step can fail with the new bytes partly in place, at a quota or a
// size limit, and the old bytes are put back then.
func writeDigest(f sidecarFile, before []byte, size int64, digest string) error {
	line := []byte(digest + "\n")
	_, err := f.WriteAt(line, 0)
	if err == nil {
		err = f.Truncate(int64(len(line)))
	}
	if err == nil {
		return nil
	}
	// Judged by reading the file, not by what the calls return. os.File
	// reports no bytes written when a write fails after some of them landed,
	// and the limit that stopped the write also fails a restore that has
	// already put back everything it needed to.
	_, _ = f.WriteAt(before[:minInt(len(before), len(line))], 0)
	_ = f.Truncate(size)
	now := make([]byte, len(before)+1)
	n, _ := f.ReadAt(now, 0)
	if n < len(before) || !bytes.Equal(now[:len(before)], before) ||
		int64(len(before)) == size && n > len(before) {
		return fmt.Errorf("%w; the old contents could not be put back", err)
	}
	return err
}

// mayReplace judges the contents read from the handle about to be written, the
// last look there is. Without force only an empty sidecar is filled, and a
// replacement that was confirmed covers only the digest that was shown.
func mayReplace(before []byte, force bool, prior *Verdict) error {
	body := strings.TrimSpace(string(before))
	if !force && body != "" || prior != nil && prior.Recorded != "" && !strings.EqualFold(body, prior.Recorded) {
		return errSidecarChanged
	}
	return nil
}

// mayCreate reports whether an absent sidecar may be created. An action that
// was confirmed as a replacement has nothing to replace then, and creating a
// file would get in the way of whoever is putting the old one back.
func mayCreate(prior *Verdict) bool { return prior == nil || prior.Outcome != OutcomeMismatch }

// previousDigest is the detail line that keeps a replaced digest in view when
// replacing it went wrong. It may exist nowhere else by then.
const previousDigest = "previous  "

func withPrevious(v Verdict, before []byte) Verdict {
	if old := strings.TrimSpace(string(before)); isSHA256(old) {
		v.Detail = append(v.Detail, previousDigest+old)
	}
	return v
}

func createPath(ctx context.Context, f File, sidecar string, opts checkOpts, buf []byte, prog progressFn, v Verdict, gate *pauseGate) Verdict {
	// An existing sidecar is honoured unless -f was given: creating is for
	// files that have none, and overwriting one silently would destroy the
	// only record of what the file used to hash to.
	hadSidecar := false
	if !opts.force {
		if stored, err := readSidecar(sidecar); err == nil {
			hadSidecar = true
			switch {
			case stored != "" && !isSHA256(stored):
				v.Token, v.Outcome = TokenMismatch, OutcomeMismatch
				v.Detail = []string{detailNotDigest}
				return v
			case stored != "" && opts.noVerify:
				v.Token, v.Outcome = TokenSkipped, OutcomeUnverified
				v.Detail = []string{"sidecar already exists, not verified"}
				return v
			case stored != "":
				current, herr := hashFile(ctx, f.Path, buf, prog, gate)
				if herr != nil {
					if errors.Is(herr, errInterrupted) {
						return Verdict{Path: f.Path, Size: f.Size}
					}
					v.Token, v.Outcome = TokenIOError, OutcomeIOError
					v.Detail = []string{"file could not be read"}
					v.Err = herr
					return v
				}
				if strings.EqualFold(stored, current) {
					v.Token, v.Outcome = TokenOK, OutcomeOK
					return v
				}
				v.Token, v.Outcome = TokenMismatch, OutcomeMismatch
				v.Detail = []string{"recorded " + stored, "now      " + current}
				v.Recorded, v.Computed = stored, current
				return v
			}
		} else if errors.Is(err, errSidecarTooBig) {
			v.Token, v.Outcome = TokenMismatch, OutcomeMismatch
			v.Detail = []string{detailNotDigest}
			return v
		} else if errors.Is(err, errSidecarNotRegular) {
			v.Token, v.Outcome = TokenIOError, OutcomeIOError
			v.Detail = []string{"sidecar is not a regular file"}
			v.Err = err
			return v
		} else if !os.IsNotExist(err) {
			v.Token, v.Outcome = TokenIOError, OutcomeIOError
			v.Detail = []string{"sidecar could not be read"}
			v.Err = err
			return v
		}
	}

	// A file that cannot be read must not get a sidecar, or an empty hash
	// would be recorded as though it were the truth.
	current, err := hashFile(ctx, f.Path, buf, prog, gate)
	if err != nil {
		if errors.Is(err, errInterrupted) {
			return Verdict{Path: f.Path, Size: f.Size}
		}
		v.Token, v.Outcome = TokenIOError, OutcomeIOError
		v.Detail = []string{"file could not be read"}
		v.Err = err
		return v
	}
	// One publisher at a time for sidecar destinations. Two overlapping roots
	// can otherwise observe a missing sidecar and both write it.
	if opts.publish != nil {
		key := f.DestKey
		if key == "" {
			key = f.Path
		}
		mu := opts.publish.lockFor(key)
		mu.Lock()
		defer mu.Unlock()
		// A queued publication must not start after cancellation.
		if ctx.Err() != nil {
			return Verdict{Path: f.Path, Size: f.Size}
		}
		// The no-overwrite decision is made under the publication lock,
		// where a sidecar written by an overlapping root is visible.
		if !opts.force {
			body, err := readSidecar(sidecar)
			if err == nil && isSHA256(body) {
				v.Created = false
				if opts.noVerify {
					v.Token, v.Outcome = TokenSkipped, OutcomeUnverified
					v.Detail = []string{"sidecar already exists, not verified"}
				} else if strings.EqualFold(body, current) {
					v.Token, v.Outcome = TokenOK, OutcomeOK
				} else {
					v.Token, v.Outcome = TokenMismatch, OutcomeMismatch
					v.Detail = []string{"recorded " + body, "now      " + current}
					v.Recorded, v.Computed = body, current
				}
				return v
			}
			// A reread that fails for any reason other than absence or an
			// oversized digest cannot authorize a replacement.
			if err != nil && !os.IsNotExist(err) && !errors.Is(err, errSidecarTooBig) {
				v.Token, v.Outcome = TokenIOError, OutcomeIOError
				v.Detail = []string{"sidecar could not be read"}
				v.Err = err
				return v
			}
			// A sidecar whose contents are now present but unusable is not
			// ours to replace, even if it was empty at the first read.
			if err == nil && body != "" {
				v.Token, v.Outcome = TokenMismatch, OutcomeMismatch
				v.Detail = []string{detailNotDigest}
				return v
			}
			if errors.Is(err, errSidecarTooBig) {
				v.Token, v.Outcome = TokenMismatch, OutcomeMismatch
				v.Detail = []string{detailNotDigest}
				return v
			}
			// A sidecar that appeared during hashing is not ours to replace.
			if !hadSidecar && err == nil {
				v.Token, v.Outcome = TokenMissing, OutcomeMissing
				v.Detail = []string{"sidecar is empty"}
				return v
			}
		}
	}
	if f.Prior != nil && !stillApplies(f.Prior, f.Path, sidecar, current) {
		// Report what is there now instead. This reads the file a second time,
		// on a path that is only taken when something else changed it.
		now := checkFile(ctx, f, checkOpts{}, buf, prog, gate)
		if now.Token != "" && now.Outcome != OutcomeOK {
			now.Detail = append(now.Detail, "changed since the scan, so no sidecar was written")
		}
		return now
	}
	// A sidecar destination that is a link would write through it to a file
	// outside the scanned tree. Refuse it rather than following the link.
	fresh := false
	if fi, err := os.Lstat(sidecar); err == nil {
		if !fi.Mode().IsRegular() || hardLinked(fi) {
			v.Token, v.Outcome = TokenIOError, OutcomeIOError
			v.Detail = []string{"sidecar destination is not a private regular file"}
			return v
		}
	} else if os.IsNotExist(err) {
		if !mayCreate(f.Prior) {
			v.Token, v.Outcome = TokenIOError, OutcomeIOError
			v.Detail = []string{"sidecar could not be written"}
			v.Err = errSidecarChanged
			return withPrevious(v, []byte(f.Prior.Recorded))
		}
		fresh = true
	} else {
		v.Token, v.Outcome = TokenIOError, OutcomeIOError
		v.Detail = []string{"sidecar destination could not be examined"}
		v.Err = err
		return v
	}
	// What is replaced is read from the handle that is written, so putting it
	// back can only ever restore this file. One that cannot be read is not
	// opened at all: its contents could be neither restored nor shown.
	var before []byte
	// A sidecar that was absent has to be created by this open. If another
	// writer got there first, that one stands.
	sf, err := openSidecarForWrite(sidecar, fresh)
	if err == nil {
		// Validate the opened entry before truncating it: the pathname
		// checked above can be replaced between the two operations.
		of, serr := sf.Stat()
		if serr != nil || !of.Mode().IsRegular() || hardLinked(of) {
			err = errSidecarNotRegular
			if serr != nil {
				err = serr
			}
		} else if before, err = io.ReadAll(io.LimitReader(sf, maxSidecarBytes)); err == nil {
			if err = mayReplace(before, opts.force, f.Prior); err == nil {
				err = writeDigest(sf, before, of.Size(), current)
			}
			// From here the digest is in the sidecar, whatever closing says.
			v.Created = err == nil
		}
	}
	if sf != nil {
		cerr := sf.Close()
		if err == nil {
			err = cerr
		}
	}
	if err != nil {
		v.Token, v.Outcome = TokenIOError, OutcomeIOError
		v.Detail = []string{"sidecar could not be written"}
		v.Err = err
		if sf == nil {
			// Never opened, so never touched. Read only to be shown.
			body, _ := readSidecar(sidecar)
			before = []byte(body)
		} else if fresh && !v.Created {
			// Not removed: between looking at it and removing it, another
			// writer could have put a digest there.
			v.Detail = append(v.Detail, "an empty or partial sidecar may have been left behind")
		}
		return withPrevious(v, before)
	}

	// Read the sidecar back and compare it against the digest still in hand.
	//
	// The digest is NOT recomputed from the source. Doing that reads every
	// file a second time, doubling the I/O of every create run, and the only
	// thing it catches beyond this comparison is media returning different
	// bytes on consecutive reads. What the read-back is for is proving the
	// sidecar landed intact, which comparing its contents does exactly.
	if opts.noVerify {
		// Written but deliberately not read back, so it has not been
		// verified and must not be counted as though it had been.
		v.Token, v.Outcome = TokenCreated, OutcomeUnverified
		v.Detail = []string{"not read back"}
		return v
	}
	return confirmSidecar(v, sidecar, current, before)
}

// confirmSidecar reads a sidecar that was just written and settles the verdict.
func confirmSidecar(v Verdict, sidecar, current string, before []byte) Verdict {
	back, err := readSidecar(sidecar)
	if err != nil {
		v.Token, v.Outcome = TokenIOError, OutcomeIOError
		v.Detail = []string{"sidecar written but could not be read back"}
		v.Err = err
		return withPrevious(v, before)
	}
	if !isSHA256(back) {
		v.Token, v.Outcome = TokenIOError, OutcomeIOError
		v.Detail = []string{"sidecar read back as something other than a digest"}
		return withPrevious(v, before)
	}
	if !strings.EqualFold(back, current) {
		v.Token, v.Outcome = TokenMismatch, OutcomeMismatch
		v.Detail = []string{
			fmt.Sprintf("sidecar read back as %s", back),
			fmt.Sprintf("expected             %s", current),
		}
		v.Recorded, v.Computed = back, current
		return withPrevious(v, before)
	}
	v.Token, v.Outcome = TokenCreated, OutcomeOK
	return v
}
