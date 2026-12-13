package snx

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/lxc/incus/client"
	"golang.org/x/sys/unix"
)

const helperPath = "/var/lib/snx/snx-file"

func (h *IncusHost) InstallFileHelper(ctx context.Context, id string) error {
	c, err := h.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Disconnect()
	i, _, err := c.GetInstance(id)
	if err != nil {
		return err
	}
	if !owned(i, id) {
		return errors.New("instance ownership mismatch")
	}
	exe, err := os.Open("/proc/self/exe")
	if err != nil {
		return err
	}
	defer exe.Close()
	return c.CreateInstanceFile(id, helperPath, incus.InstanceFileArgs{Content: exe, Mode: 0755, Type: "file", WriteMode: "overwrite"})
}

// Only a zero length block commits a stream. Incus can turn transport
// failures into EOF in either direction.
type blockWriter struct{ dst io.Writer }

func (w blockWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		n := min(len(p), 64<<10)
		if err := binary.Write(w.dst, binary.BigEndian, uint32(n)); err != nil {
			return total, err
		}
		m, err := w.dst.Write(p[:n])
		total += m
		if err != nil {
			return total, err
		}
		if m != n {
			return total, io.ErrShortWrite
		}
		p = p[n:]
	}
	return total, nil
}

type blockReader struct {
	src  io.Reader
	left uint32
}

func (r *blockReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		if err := binary.Read(r.src, binary.BigEndian, &r.left); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return 0, err
		}
		if r.left == 0 {
			return 0, io.EOF
		}
	}
	n, err := r.src.Read(p[:min(len(p), int(r.left))])
	r.left -= uint32(n)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

const (
	fileInvalid = 64
	fileMissing = 66
)

// FileExitCode is the snx-file helper's process status. Only a confirmed
// guest exit can classify a missing path (a missing Incus socket cannot).
func FileExitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, os.ErrNotExist):
		return fileMissing
	case errors.Is(err, errInvalidFile), errors.Is(err, unix.EISDIR), errors.Is(err, unix.ENOTDIR),
		errors.Is(err, unix.ELOOP), errors.Is(err, unix.EXDEV), errors.Is(err, unix.ENAMETOOLONG):
		return fileInvalid
	default:
		return 1
	}
}

// FileMain runs inside the guest when invoked as snx-file.
func FileMain(args []string, src io.Reader, dst io.Writer) error {
	root, err := os.OpenRoot("/")
	if err != nil {
		return err
	}
	defer root.Close()
	return fileCommand(root, args, src, dst)
}

func fileCommand(root *os.Root, args []string, src io.Reader, dst io.Writer) error {
	if len(args) != 2 {
		return fmt.Errorf("expected operation and file path: %w", errInvalidFile)
	}
	switch args[0] {
	case "upload":
		return writeFile(root, args[1], &blockReader{src: src})
	case "download":
		if err := readFile(root, args[1], blockWriter{dst}); err != nil {
			return err
		}
		return binary.Write(dst, binary.BigEndian, uint32(0))
	default:
		return fmt.Errorf("unknown file operation: %w", errInvalidFile)
	}
}

func (h *IncusHost) Upload(id, p string, src io.Reader) error {
	return transfer(h, id, "upload", p, src, nil)
}

func (h *IncusHost) Download(id, p string, dst io.Writer) error {
	return transfer(h, id, "download", p, nil, dst)
}

func transfer(host Host, id, op, p string, src io.Reader, dst io.Writer) error {
	r, w := io.Pipe()
	cmd := Process{Dir: "/", Argv: []string{helperPath, op, p}, Stdout: io.Discard, Stderr: io.Discard}
	if op == "upload" {
		cmd.Stdin = r
	} else {
		cmd.Stdout = w
	}
	handle, err := host.Run(context.Background(), id, cmd)
	if err != nil {
		r.Close()
		w.Close()
		return err
	}
	done := make(chan error, 1)
	go func() {
		code, err := handle.Wait()
		if err != nil && !errors.Is(err, errExecFailed) {
			err = errors.Join(errExecUncertain, err)
		}
		if err == nil && code != 0 {
			switch code {
			case fileMissing:
				err = fault("not_found", id, fmt.Errorf("%s %q: %w", op, p, os.ErrNotExist))
			case fileInvalid:
				err = fault("invalid_request", id, fmt.Errorf("%s %q: %w", op, p, errInvalidFile))
			default:
				err = fmt.Errorf("snx-file %s exit %d", op, code)
			}
		}
		if op == "upload" {
			r.Close()
		} else {
			w.Close()
		}
		done <- err
	}()
	if op == "upload" {
		_, err = io.Copy(blockWriter{w}, src)
		if err == nil {
			err = binary.Write(w, binary.BigEndian, uint32(0))
		}
		w.Close()
	} else {
		_, err = io.Copy(dst, &blockReader{src: r})
		// Consume remaining websocket frames even if the client disconnected.
		_, _ = io.Copy(io.Discard, r)
		r.Close()
	}
	return errors.Join(err, <-done)
}
