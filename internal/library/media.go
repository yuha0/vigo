package library

import (
	"context"
	"os"
	"path/filepath"

	"github.com/yuha0/vigo/internal/errs"
	"github.com/yuha0/vigo/internal/imageprep"
)

const (
	thumbSize      = 480
	thumbQuality   = 80
	previewSize    = 2048
	previewQuality = 85
)

// scaled returns an upright JPEG of data no larger than size x size.
// Decoding takes tens of MB per photo, so it runs one at a time.
func (l *Library) scaled(ctx context.Context, data []byte, size, quality int) ([]byte, error) {
	select {
	case l.decode <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-l.decode }()
	return imageprep.Scaled(data, size, size, quality)
}

// Preview returns an upright JPEG of an artwork's stored image with its
// long side at most 2048 pixels, for the crop editor.
func (l *Library) Preview(ctx context.Context, id string) ([]byte, string, error) {
	hash, ok := hashOf(id)
	if !ok {
		return nil, "", errs.New(ErrNotFound, "TV-only artworks have no preview")
	}
	file := filepath.Join(l.o.CacheDir, "preview", hash+".jpg")
	etag := `"` + hash[:16] + `-p"`
	if b, err := os.ReadFile(file); err == nil {
		return b, etag, nil
	}
	v, err, _ := l.media.Do(file, func() (any, error) {
		data, err := storedImage(context.WithoutCancel(ctx), l.pool, id)
		if err != nil {
			return nil, err
		}
		out, err := l.scaled(ctx, data, previewSize, previewQuality)
		if err != nil {
			return nil, err
		}
		if err := writeAtomic(file, out); err != nil {
			l.log.Warn("cache preview", "file", file, "err", err)
		}
		return out, nil
	})
	if err != nil {
		return nil, "", err
	}
	return v.([]byte), etag, nil
}

func writeAtomic(file string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}
