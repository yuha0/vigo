// Package file is a source backed by a directory tree, which vigo imports
// from and never writes to:
//
//	file:///srv/art?id=frame
//	file:.dev/art                        relative to the working directory
//
// Every access goes through os.Root, so no path, symlink included, can
// reach outside the root.
package file

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/yuha0/vigo/internal/errs"
	"github.com/yuha0/vigo/internal/source"
)

func init() { source.Register("file", Open) }

// Source is a directory tree: a Scanner and Reader.
type Source struct {
	id   string
	root string
}

// Open creates a source from a file URL. The root is not checked here:
// a missing root is reported by each scan, so a share mounted late still
// works.
func Open(u *url.URL, id string) (source.Source, error) {
	p := u.Path
	if u.Opaque != "" {
		p = u.Opaque
	}
	if u.Host != "" && u.Host != "localhost" {
		return nil, fmt.Errorf("file source: host %q is not supported; use file:///path", u.Host)
	}
	if p == "" {
		return nil, errors.New("file source: empty path")
	}
	return &Source{id: id, root: filepath.Clean(p)}, nil
}

func (s *Source) ID() string      { return s.id }
func (s *Source) Kind() string    { return "file" }
func (s *Source) Display() string { return s.root }

func (s *Source) openRoot() (*os.Root, error) {
	fi, err := os.Stat(s.root)
	if err != nil {
		return nil, fmt.Errorf("file source %s: %w", s.id, err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("file source %s: %s is not a directory", s.id, s.root)
	}
	r, err := os.OpenRoot(s.root)
	if err != nil {
		return nil, fmt.Errorf("file source %s: %w", s.id, err)
	}
	return r, nil
}

func isHidden(name string) bool { return strings.HasPrefix(name, ".") }

// Scan walks the tree. Hidden entries are skipped, symlinks are not
// followed, and any error fails the whole scan.
func (s *Source) Scan(ctx context.Context) ([]source.Entry, error) {
	r, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []source.Entry
	err = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if p == "." {
			return nil
		}
		if isHidden(d.Name()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !source.IsImage(d.Name()) {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, source.Entry{Path: p, Size: fi.Size(), ModTime: fi.ModTime()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("file source %s: scan: %w", s.id, err)
	}
	return out, nil
}

func clean(p string) (string, error) {
	c, err := source.CleanPath(p)
	if err != nil {
		return "", err
	}
	if c == "" {
		return "", errs.New(source.ErrInvalidPath, "the file path is empty")
	}
	return c, nil
}

func (s *Source) Open(ctx context.Context, p string) (io.ReadCloser, error) {
	c, err := clean(p)
	if err != nil {
		return nil, err
	}
	r, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	f, err := r.Open(c)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errs.New(source.ErrNotFound, "no file %s", c)
	}
	if err != nil {
		return nil, fmt.Errorf("file source %s: %w", s.id, err)
	}
	return f, nil
}
