package redact_test

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-util/redact"
)

func TestMask(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"空串", "", ""},
		{"纯空白", "   ", ""},
		{"短串", "abc", "****"},
		{"恰好 8 字符", "12345678", "****"},
		{"9 字符保留首尾", "123456789", "1234****6789"},
		{"带空白先 Trim", "  sk-1234567890  ", "sk-1****7890"},
		{"长串", "abcdefghijklmnop", "abcd****mnop"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := redact.Mask(c.in); got != c.want {
				t.Fatalf("Mask(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestIsSecretName(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"apikey 驼峰", "apiKey", true},
		{"api_key 大写", "API_KEY", true},
		{"x-api-key 头", "x-api-key", true},
		{"Authorization 头", "Authorization", true},
		{"token", "TOKEN", true},
		{"clientSecret", "clientSecret", true},
		{"passwd", "passwd", true},
		{"credential", "credential", true},
		{"子串命中", "tokenizer", true},
		{"普通名字", "user", false},
		{"空串", "", false},
		{"近似但非密钥", "keyword", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := redact.IsSecretName(c.in); got != c.want {
				t.Fatalf("IsSecretName(%q) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

func TestText(t *testing.T) {
	cases := []struct {
		name    string
		s       string
		secrets []string
		want    string
	}{
		{"单处替换", "key=sk-123456", []string{"sk-123456"}, "key=***"},
		{"多处替换", "a sk-aaaa b sk-aaaa", []string{"sk-aaaa"}, "a *** b ***"},
		{"多个密钥", "id=sk-11111 pwd=hunter22", []string{"sk-11111", "hunter22"}, "id=*** pwd=***"},
		{"空密钥跳过", "abc", []string{""}, "abc"},
		{"过短密钥跳过", "ab", []string{"ab"}, "ab"},
		{"无密钥原样", "abc", nil, "abc"},
		{"密钥未出现原样", "abc", []string{"zzz"}, "abc"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := redact.Text(c.s, c.secrets...); got != c.want {
				t.Fatalf("Text(%q, %q) = %q, want %q", c.s, c.secrets, got, c.want)
			}
		})
	}
}
