package library

import (
	"slices"
	"strings"
	"testing"
)

func TestSystemTags(t *testing.T) {
	tests := []struct {
		name string
		f    facts
		want []string
	}{
		{"art store", facts{tvOnly: true, contentType: "server", onTV: true, categories: []string{"MY-C0004"}},
			[]string{"status/on-tv", "tv-category/MY-C0004"}},
		{"outside upload", facts{tvOnly: true, contentType: "mobile", onTV: true},
			[]string{"status/on-tv"}},
		{"synced 4K file", facts{paths: []string{"2024/snow.jpg"}, onTV: true, width: 3840, height: 2160},
			[]string{"folder/2024", "status/on-tv"}},
		{"low-res portrait upload", facts{width: 1080, height: 1920},
			[]string{"issue/aspect-ratio", "issue/low-resolution"}},
		{"within 1% of 16:9", facts{paths: []string{"a.jpg"}, width: 3860, height: 2160},
			nil},
		{"4:3", facts{width: 4032, height: 3024},
			[]string{"issue/aspect-ratio"}},
		{"seen in two folders", facts{paths: []string{"x/1.jpg", "y/1.jpg"}, width: 3840, height: 2160},
			[]string{"folder/x", "folder/y"}},
	}
	for _, tt := range tests {
		if got := systemTags(tt.f); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestCheckTitle(t *testing.T) {
	for in, want := range map[string]string{"  Lake  ": "Lake", "": "", "家族の写真": "家族の写真"} {
		if got, err := checkTitle(in); err != nil || got != want {
			t.Errorf("checkTitle(%q) = %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"tab\tbed", strings.Repeat("a", 121)} {
		if _, err := checkTitle(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCheckUserTag(t *testing.T) {
	for _, ok := range []string{"favourite", "Winter 2024", "家族"} {
		if _, err := checkUserTag(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "  ", "folder/x", "tab\tbed", string(make([]rune, 65))} {
		if _, err := checkUserTag(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
