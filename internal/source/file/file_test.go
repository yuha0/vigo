package file

import (
	"context"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yuha0/vigo/internal/source"
)

func open(t *testing.T, raw string) source.Source {
	t.Helper()
	s, err := source.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func paths(entries []source.Entry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Path)
	}
	slices.Sort(out)
	return out
}

func TestScan(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{
		"a.jpg", "b.JPEG", "c.png", "notes.txt", "photo.heic",
		".hidden.jpg", ".thumbs/x.jpg", "2024/d.jpg", "2024/.e.jpg", "2024/deep/f.png",
	} {
		write(t, root, p, "x")
	}
	os.Symlink(filepath.Join(root, "a.jpg"), filepath.Join(root, "link.jpg"))
	outside := t.TempDir()
	write(t, outside, "secret.jpg", "x")
	os.Symlink(outside, filepath.Join(root, "escape"))

	s := open(t, "file://"+root+"?id=art")
	entries, err := s.(source.Scanner).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"2024/d.jpg", "2024/deep/f.png", "a.jpg", "b.JPEG", "c.png"}
	if got := paths(entries); !slices.Equal(got, want) {
		t.Errorf("scan = %v, want %v", got, want)
	}
	for _, e := range entries {
		if e.Size != 1 || e.ModTime.IsZero() {
			t.Errorf("%s: size %d mtime %v", e.Path, e.Size, e.ModTime)
		}
	}
}

func TestMissingOrUnreadableRootIsAnError(t *testing.T) {
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "unmounted")
	if _, err := open(t, "file://"+missing).(source.Scanner).Scan(ctx); err == nil {
		t.Error("missing root scanned as empty")
	}
	f := filepath.Join(t.TempDir(), "file.jpg")
	os.WriteFile(f, nil, 0o644)
	if _, err := open(t, "file://"+f).(source.Scanner).Scan(ctx); err == nil {
		t.Error("a file as root scanned as empty")
	}
	if os.Geteuid() != 0 {
		root := t.TempDir()
		write(t, root, "ok.jpg", "x")
		write(t, root, "locked/a.jpg", "x")
		os.Chmod(filepath.Join(root, "locked"), 0)
		defer os.Chmod(filepath.Join(root, "locked"), 0o755)
		if _, err := open(t, "file://"+root).(source.Scanner).Scan(ctx); err == nil {
			t.Error("unreadable subdirectory gave a partial listing")
		}
	}
}

func TestPathTraversal(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	root := filepath.Join(parent, "art")
	write(t, root, "in.jpg", "inside")
	write(t, parent, "outside.jpg", "outside")
	os.Symlink(filepath.Join(parent, "outside.jpg"), filepath.Join(root, "link.jpg"))
	os.Symlink(parent, filepath.Join(root, "up"))
	s := open(t, "file://"+root).(*Source)

	bad := []string{"../outside.jpg", "/etc/passwd", "a/../../outside.jpg", "..", ".hidden.jpg", "x/.git/y.jpg", "a\\b.jpg", "", "nul\x00.jpg"}
	for _, p := range bad {
		if _, err := s.Open(ctx, p); err == nil {
			t.Errorf("Open(%q) succeeded", p)
		}
	}
	for _, p := range []string{"link.jpg", "up/outside.jpg"} {
		if rc, err := s.Open(ctx, p); err == nil {
			b, _ := io.ReadAll(rc)
			rc.Close()
			t.Errorf("Open(%q) escaped the root and read %q", p, b)
		}
	}
}

func TestIDs(t *testing.T) {
	a, _ := url.Parse("file:///srv/art")
	b, _ := url.Parse("file:///srv/art/")
	c, _ := url.Parse("file:///srv/other")
	ida, _ := source.ID(a)
	idb, _ := source.ID(b)
	idc, _ := source.ID(c)
	if ida != idb || ida == idc || !strings.HasPrefix(ida, "h") || len(ida) != 11 {
		t.Errorf("ids %q %q %q", ida, idb, idc)
	}
	named, _ := url.Parse("file:///srv/art?id=frame")
	if id, _ := source.ID(named); id != "frame" {
		t.Errorf("explicit id = %q", id)
	}
	for _, bad := range []string{"file:///x?id=Art", "file:///x?id=art-store", "file:///x?id=upload", "file:///x?id=tv", "file:///x?id=true", "file:///x?id=a/b"} {
		u, _ := url.Parse(bad)
		if _, err := source.ID(u); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if _, err := source.NewRegistry([]string{"file:///a?id=x", "file:///b?id=x"}); err == nil {
		t.Error("duplicate ids accepted")
	}
	if _, err := source.NewRegistry([]string{"s3://bucket"}); err == nil {
		t.Error("unknown scheme accepted")
	}
	rel := open(t, "file:.dev/art")
	if rel.Display() != ".dev/art" {
		t.Errorf("relative display = %q", rel.Display())
	}
}

func TestRegistryFlags(t *testing.T) {
	r, err := source.NewRegistry(nil)
	if err != nil || !r.ArtStoreEnabled() || len(r.All()) != 0 {
		t.Fatalf("defaults: %v %v %v", err, r.ArtStoreEnabled(), r.All())
	}
	r, err = source.NewRegistry([]string{"art-store=false", "file:///a?id=on", "file:///b?id=off=false", "file:///c?id=yes=true"})
	if err != nil {
		t.Fatal(err)
	}
	if r.ArtStoreEnabled() {
		t.Error("art-store=false left the Art Store enabled")
	}
	var ids []string
	for _, s := range r.All() {
		ids = append(ids, s.ID())
	}
	if !slices.Equal(ids, []string{"on", "yes"}) || !slices.Equal(r.Disabled(), []string{"off"}) {
		t.Errorf("enabled %v, disabled %v", ids, r.Disabled())
	}
	if got := r.EnabledIDs(); !slices.Equal(got, []string{"upload", "tv", "on", "yes"}) {
		t.Errorf("EnabledIDs = %v", got)
	}
	for _, bad := range [][]string{{"art-store", "art-store=false"}, {"=true"}, {"file:///a?id=x", "file:///b?id=x=false"}} {
		if _, err := source.NewRegistry(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}
