package mimex_test

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-util/mimex"
)

func TestByExt(t *testing.T) {
	cases := []struct{ name, ext, want string }{
		{"html dot", ".html", "text/html; charset=utf-8"},
		{"htm no dot upper", "HTM", "text/html; charset=utf-8"},
		{"css", ".css", "text/css; charset=utf-8"},
		{"js", "js", "application/javascript; charset=utf-8"},
		{"json", ".json", "application/json; charset=utf-8"},
		{"xml", ".xml", "application/xml; charset=utf-8"},
		{"png", ".png", "image/png"},
		{"jpg", ".jpg", "image/jpeg"},
		{"jpeg", ".JPEG", "image/jpeg"},
		{"gif", ".gif", "image/gif"},
		{"svg", ".svg", "image/svg+xml"},
		{"pdf", ".pdf", "application/pdf"},
		{"txt", ".txt", "text/plain; charset=utf-8"},
		{"unknown", ".bin", "application/octet-stream"},
		{"empty", "", "application/octet-stream"},
		{"md unknown", ".md", "application/octet-stream"},
	}
	for _, c := range cases {
		if got := mimex.ByExt(c.ext); got != c.want {
			t.Errorf("%s: ByExt(%q) = %q, want %q", c.name, c.ext, got, c.want)
		}
	}
}

func TestIsText(t *testing.T) {
	cases := []struct {
		mime string
		want bool
	}{
		{"text/plain", true},
		{"text/html; charset=utf-8", true},
		{"application/json", true},
		{"application/xml", true},
		{"application/yaml", true},
		{"application/toml", true},
		{"application/javascript", true},
		{"application/ld+json", true},
		{"application/vnd.api+xml", true},
		{"image/png", false},
		{"application/pdf", false},
		{"application/octet-stream", false},
		{"", false},
	}
	for _, c := range cases {
		if got := mimex.IsText(c.mime); got != c.want {
			t.Errorf("IsText(%q) = %v, want %v", c.mime, got, c.want)
		}
	}
}
