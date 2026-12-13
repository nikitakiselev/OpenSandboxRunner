package snx

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

var errInvalidFile = errors.New("expected a regular file at a permitted guest path")

func checkPath(p string, upload bool) error {
	if !path.IsAbs(p) || p == "/" || path.Clean(p) != p || strings.ContainsRune(p, 0) {
		return fmt.Errorf("absolute file path without traversal required: %w", errInvalidFile)
	}
	if upload {
		for _, reserved := range []string{"/workspace", "/var/lib/snx", "/proc", "/sys", "/dev"} {
			if p == reserved || strings.HasPrefix(p, reserved+"/") {
				return fmt.Errorf("protected upload path: %w", errInvalidFile)
			}
		}
	}
	return nil
}

// Serialize launch with stop/start. The first read happens after Run,
// so a slow client cannot hold the lifecycle lock during the transfer.
type uploadReader struct {
	src    io.Reader
	unlock func()
}

func (r uploadReader) Read(p []byte) (int, error) {
	r.unlock()
	return r.src.Read(p)
}

func (s *Service) Upload(id, p string, src io.Reader) error {
	if err := checkPath(p, true); err != nil {
		return fault("invalid_request", id, err)
	}
	unlock := sync.OnceFunc(s.lockPorts(id))
	defer unlock()
	_, release, err := s.claim(s.daemon, id, "upload")
	if err != nil {
		return err
	}
	err = s.host.Upload(id, p, uploadReader{src, unlock})
	if !errors.Is(err, errExecUncertain) {
		release()
	}
	return hostError(id, err)
}

func (s *Service) Download(id, p string, dst io.Writer) error {
	if err := checkPath(p, false); err != nil {
		return fault("invalid_request", id, err)
	}
	b, err := s.Inspect(s.daemon, id)
	if err != nil {
		return err
	}
	if s.expired(b) {
		return fault("expired", id, ErrExpired)
	}
	if b.State != Running {
		return fault("busy", id, ErrBusy)
	}
	return hostError(id, s.host.Download(id, p, dst))
}

func writeFile(root *os.Root, p string, src io.Reader) error {
	if err := checkPath(p, true); err != nil {
		return err
	}
	base, err := root.Open(".")
	if err != nil {
		return err
	}
	defer base.Close()
	// Keep the same directory descriptor through creation, cleanup and rename.
	dir, err := unix.Openat2(int(base.Fd()), path.Dir(p[1:]), &unix.OpenHow{
		Flags:   unix.O_DIRECTORY | unix.O_PATH | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	tmp := ".snx-upload-" + newToken()
	fd, err := unix.Openat(dir, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), tmp)
	_, err = io.Copy(f, src)
	err = errors.Join(err, f.Close())
	if err == nil {
		err = unix.Renameat(dir, tmp, dir, path.Base(p))
	}
	if err != nil {
		return errors.Join(err, unix.Unlinkat(dir, tmp, 0))
	}
	return nil
}

func readFile(root *os.Root, p string, dst io.Writer) error {
	if err := checkPath(p, false); err != nil {
		return err
	}
	// os.Root rejects absolute symlinks. Interpret the managed checkout link
	// relative to the guest root, keeping the subsequent open confined.
	if strings.HasPrefix(p, "/workspace/") {
		link, err := root.Readlink("workspace")
		if err != nil {
			return err
		}
		p = path.Join(link, p[len("/workspace"):])
		if !strings.HasPrefix(p, "/var/lib/snx/trees/") {
			return errInvalidFile
		}
	}
	f, err := root.OpenFile(p[1:], os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errInvalidFile
	}
	_, err = io.Copy(dst, f)
	return err
}
