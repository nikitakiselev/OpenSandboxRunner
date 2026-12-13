package snx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"

	"github.com/lxc/incus/client"
	"github.com/lxc/incus/shared/api"
)

func (h *IncusHost) PruneTrees(ctx context.Context, id string) error {
	c, err := h.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Disconnect()
	i, _, err := c.GetInstance(id)
	if err != nil {
		return err
	}
	if !owned(i, id) || i.StatusCode != api.Stopped {
		return errors.New("owned, stopped instance required")
	}
	return pruneTrees(c, id)
}

type instanceFiles interface {
	GetInstanceFile(string, string) (io.ReadCloser, *incus.InstanceFileResponse, error)
	DeleteInstanceFile(string, string) error
}

var treeName = regexp.MustCompile("^snx-[0-9a-f]{32}$")

// The link in the stopped rootfs is authoritative, even if SNX died between
// rename and the SQLite commit. Never traverse a symlink during removal.
func pruneTrees(c instanceFiles, id string) error {
	const trees = "/var/lib/snx/trees"
	const admin = "/var/lib/snx/repo.git/worktrees"
	read := func(p, kind string) (string, error) {
		r, info, err := c.GetInstanceFile(id, p)
		if err != nil {
			return "", err
		}
		if r != nil {
			defer r.Close()
		}
		if info.Type != kind || r == nil {
			return "", fmt.Errorf("expected %s at %s", kind, p)
		}
		data, err := io.ReadAll(io.LimitReader(r, 4096))
		return string(data), err
	}
	link, err := read("/workspace", "symlink")
	if err != nil {
		return err
	}
	active := path.Base(link)
	if link != trees+"/"+active || (!treeName.MatchString(active) && active != "empty") {
		return fmt.Errorf("invalid workspace link %q", link)
	}
	list := func(p string) ([]string, error) {
		r, info, err := c.GetInstanceFile(id, p)
		if err != nil {
			return nil, err
		}
		if r != nil {
			r.Close()
		}
		if info.Type != "directory" {
			return nil, fmt.Errorf("expected directory at %s", p)
		}
		return info.Entries, nil
	}
	for _, parent := range []string{"/var", "/var/lib", "/var/lib/snx", "/var/lib/snx/repo.git"} {
		if _, err = list(parent); err != nil {
			return err
		}
	}
	entries, err := list(trees)
	if err != nil {
		return err
	}
	if _, err = list(link); err != nil {
		return err
	}
	for _, name := range entries {
		if name != active && treeName.MatchString(name) {
			if err = removeTree(c, id, trees+"/"+name); err != nil {
				return err
			}
		}
	}
	entries, err = list(admin)
	if api.StatusErrorCheck(err, 404) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, name := range entries {
		if name == active || !treeName.MatchString(name) {
			continue
		}
		dir := admin + "/" + name
		if _, err = list(dir); err != nil {
			return err
		}
		gitdir, err := read(dir+"/gitdir", "file")
		if err != nil && !api.StatusErrorCheck(err, 404) {
			return err
		}
		if err == nil && strings.TrimSuffix(gitdir, "\n") != trees+"/"+name+"/.git" {
			continue
		}
		if err = removeTree(c, id, dir); err != nil {
			return err
		}
	}
	return nil
}

func removeTree(c instanceFiles, id, p string) error {
	r, info, err := c.GetInstanceFile(id, p)
	if err != nil {
		return err
	}
	if r != nil {
		r.Close()
	}
	if info.Type == "directory" {
		for _, entry := range info.Entries {
			if entry == "" || entry == "." || entry == ".." || strings.Contains(entry, "/") {
				return errors.New("invalid rootfs directory entry")
			}
			if err = removeTree(c, id, p+"/"+entry); err != nil {
				return err
			}
		}
	}
	return c.DeleteInstanceFile(id, p)
}
