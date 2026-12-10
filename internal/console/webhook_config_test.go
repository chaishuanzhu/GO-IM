package console

import (
	"testing"

	"github.com/im/internal/appauth"
)

func TestValidateWebhookConfig(t *testing.T) {
	cases := []struct {
		name string
		app  appauth.App
		ok   bool
	}{
		{"nothing configured", appauth.App{}, true},
		{"webhook with secret", appauth.App{WebhookURL: "https://pc.example/im/webhook", WebhookSecret: "s"}, true},
		{"webhook without secret", appauth.App{WebhookURL: "https://pc.example/im/webhook"}, false},
		{"before_send without secret", appauth.App{BeforeSendURL: "http://pc:8090/check"}, false},
		{"non-http scheme", appauth.App{WebhookURL: "ftp://x/y", WebhookSecret: "s"}, false},
		{"no host", appauth.App{BeforeSendURL: "http:///path", WebhookSecret: "s"}, false},
		{"garbage", appauth.App{WebhookURL: "::not a url", WebhookSecret: "s"}, false},
	}
	for _, c := range cases {
		msg := validateWebhookConfig(&c.app)
		if (msg == "") != c.ok {
			t.Errorf("%s: got %q, want ok=%v", c.name, msg, c.ok)
		}
	}
}
