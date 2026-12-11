//go:build linux

package repopool

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// openPrivateDir opens <projectAbs>/test-data/private one segment at a time with O_NOFOLLOW.
// projectAbs must come from ResolveDir (already confined to the pool root).
func openPrivateDir(projectAbs string) (*os.File, error) {
	fd, err := syscall.Open(projectAbs, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrPrivateDir
	}
	for _, seg := range strings.Split(PrivateDir, "/") {
		next, err := syscall.Openat(fd, seg, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		_ = syscall.Close(fd)
		if err != nil {
			return nil, ErrPrivateDir
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), filepath.Join(projectAbs, PrivateDir)), nil
}

func statAt(dir *os.File, name string) (unix.Stat_t, error) {
	var st unix.Stat_t
	err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	return st, err
}

func isRegular(st unix.Stat_t) bool { return st.Mode&unix.S_IFMT == unix.S_IFREG }

func fileInfo(name string, st unix.Stat_t) PrivateFile {
	return PrivateFile{Name: name, Size: st.Size, Modified: time.Unix(st.Mtim.Sec, st.Mtim.Nsec).UTC(), ReadOnly: PrivateReadOnly(name)}
}

// ListPrivate lists the regular files of the private directory with a valid name, sorted.
func (p *Pool) ListPrivate(projectAbs string) ([]PrivateFile, error) {
	dir, err := openPrivateDir(projectAbs)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, ErrPrivateDir
	}
	out := []PrivateFile{}
	for _, n := range names {
		if CheckPrivateName(n) != nil {
			continue
		}
		st, err := statAt(dir, n)
		if err != nil || !isRegular(st) {
			continue
		}
		out = append(out, fileInfo(n, st))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ReadPrivate returns the content of one file.
func (p *Pool) ReadPrivate(projectAbs, name string) ([]byte, PrivateFile, error) {
	if err := CheckPrivateName(name); err != nil {
		return nil, PrivateFile{}, err
	}
	dir, err := openPrivateDir(projectAbs)
	if err != nil {
		return nil, PrivateFile{}, err
	}
	defer dir.Close()
	fd, err := syscall.Openat(int(dir.Fd()), name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ENOENT) {
		return nil, PrivateFile{}, ErrPrivateNotFound
	}
	if err != nil {
		return nil, PrivateFile{}, ErrPrivateNotRegular
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || !isRegular(st) {
		return nil, PrivateFile{}, ErrPrivateNotRegular
	}
	if st.Size > MaxPrivateFileBytes {
		return nil, PrivateFile{}, ErrPrivateTooLarge
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxPrivateFileBytes+1))
	if err != nil {
		return nil, PrivateFile{}, err
	}
	if len(b) > MaxPrivateFileBytes {
		return nil, PrivateFile{}, ErrPrivateTooLarge
	}
	return b, fileInfo(name, st), nil
}

// ignoredUntracked reports whether <PrivateDir>/name is git-ignored and not tracked in the clone.
func ignoredUntracked(ctx context.Context, projectAbs, name string) bool {
	rel := PrivateDir + "/" + name
	sd := []string{projectAbs}
	if _, err := run(ctx, projectAbs, sd, 10*time.Second, "git", "check-ignore", "-q", "--", rel); err != nil {
		return false
	}
	if _, err := run(ctx, projectAbs, sd, 10*time.Second, "git", "ls-files", "--error-unmatch", "--", rel); err == nil {
		return false
	}
	return true
}

func (p *Pool) lockPrivate(ctx context.Context, projectAbs string) (func(), error) {
	key := projectAbs
	if root, err := gitTopLevel(ctx, projectAbs); err == nil {
		key = root // checkout/sync lock the clone root, which differs from the project dir in a monorepo
	}
	return p.lockWait(ctx, key, 10*time.Second)
}

func gitTopLevel(ctx context.Context, dir string) (string, error) {
	out, err := run(ctx, dir, []string{dir}, 10*time.Second, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return filepath.Clean(strings.TrimSpace(out)), nil
}

// WritePrivate creates or replaces one file (decision 4) and returns its description.
func (p *Pool) WritePrivate(ctx context.Context, projectAbs, name string, data []byte) (PrivateFile, error) {
	if err := CheckPrivateName(name); err != nil {
		return PrivateFile{}, err
	}
	if PrivateReadOnly(name) {
		return PrivateFile{}, ErrPrivateReadOnly
	}
	if len(data) > MaxPrivateFileBytes {
		return PrivateFile{}, ErrPrivateTooLarge
	}
	unlock, err := p.lockPrivate(ctx, projectAbs)
	if err != nil {
		return PrivateFile{}, err
	}
	defer unlock()
	if !ignoredUntracked(ctx, projectAbs, name) {
		return PrivateFile{}, ErrPrivateNotIgnored
	}
	dir, err := openPrivateDir(projectAbs)
	if err != nil {
		return PrivateFile{}, err
	}
	defer dir.Close()
	dfd := int(dir.Fd())
	if st, err := statAt(dir, name); err == nil {
		if !isRegular(st) {
			return PrivateFile{}, ErrPrivateNotRegular
		}
	} else if errors.Is(err, syscall.ENOENT) {
		files, err := p.ListPrivate(projectAbs)
		if err != nil {
			return PrivateFile{}, err
		}
		if len(files) >= MaxPrivateFiles {
			return PrivateFile{}, ErrPrivateTooMany
		}
	} else {
		return PrivateFile{}, ErrPrivateNotRegular
	}

	tmp := tempName()
	fd, err := syscall.Openat(dfd, tmp, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return PrivateFile{}, err
	}
	f := os.NewFile(uintptr(fd), tmp)
	cleanup := func() { _ = f.Close(); _ = unix.Unlinkat(dfd, tmp, 0) }
	if _, err := f.Write(data); err != nil {
		cleanup()
		return PrivateFile{}, err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return PrivateFile{}, err
	}
	if p.ownerSet {
		if err := syscall.Fchown(fd, p.ownerUID, p.ownerGID); err != nil {
			cleanup()
			return PrivateFile{}, ErrPrivateOwner
		}
	}
	if err := f.Close(); err != nil {
		_ = unix.Unlinkat(dfd, tmp, 0)
		return PrivateFile{}, err
	}
	if err := unix.Renameat(dfd, tmp, dfd, name); err != nil {
		_ = unix.Unlinkat(dfd, tmp, 0)
		return PrivateFile{}, err
	}
	st, err := statAt(dir, name)
	if err != nil {
		return PrivateFile{}, err
	}
	return fileInfo(name, st), nil
}

// DeletePrivate removes one editable file.
func (p *Pool) DeletePrivate(ctx context.Context, projectAbs, name string) error {
	if err := CheckPrivateName(name); err != nil {
		return err
	}
	if PrivateReadOnly(name) {
		return ErrPrivateReadOnly
	}
	unlock, err := p.lockPrivate(ctx, projectAbs)
	if err != nil {
		return err
	}
	defer unlock()
	dir, err := openPrivateDir(projectAbs)
	if err != nil {
		return err
	}
	defer dir.Close()
	st, err := statAt(dir, name)
	if errors.Is(err, syscall.ENOENT) {
		return ErrPrivateNotFound
	}
	if err != nil || !isRegular(st) {
		return ErrPrivateNotRegular
	}
	if !ignoredUntracked(ctx, projectAbs, name) {
		return ErrPrivateNotIgnored
	}
	return unix.Unlinkat(int(dir.Fd()), name, 0)
}
