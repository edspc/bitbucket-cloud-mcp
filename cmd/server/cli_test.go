package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestRequestIntervalConfiguration(t *testing.T) {
	var out bytes.Buffer
	for _, invalid := range []string{"", "-1", "60001", "1.5"} {
		if _, handled, err := commandLine([]string{"--request-interval-ms=" + invalid}, &out); !handled || err == nil {
			t.Fatalf("invalid interval %q was accepted", invalid)
		}
	}
	options, handled, err := commandLine([]string{"--request-interval-ms", "0"}, &out)
	if handled || err != nil || options.requestIntervalMS != "0" || out.Len() != 0 {
		t.Fatalf("options = %+v, handled = %t, error = %v", options, handled, err)
	}
	for _, tc := range []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "default", want: 50 * time.Millisecond},
		{name: "override", value: "250", want: 250 * time.Millisecond},
		{name: "disabled", value: "0", want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := configFromLookup(func(name string) (string, bool) {
				if name == requestIntervalEnv {
					return tc.value, tc.value != ""
				}
				return "example", true
			})
			if err != nil || cfg.RequestInterval != tc.want {
				t.Fatalf("request interval = %s, want %s, error = %v", cfg.RequestInterval, tc.want, err)
			}
		})
	}
}

func TestCommandLine(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		handled bool
		want    string
		wantErr bool
	}{
		{"defaults", nil, false, "", false},
		{"read-only", []string{"--read-only"}, false, "", false},
		{"version", []string{"--version"}, true, binaryName + " " + version + "\n", false},
		{"help", []string{"--help"}, true, "Usage: " + binaryName + transportArgs, false},
		{"short help", []string{"-h"}, true, "Usage:", false},
		{"repository or project", []string{"--help"}, true, "either list allows a repository", false},
		{"unknown", []string{"--unknown"}, true, "", true},
		{"positional", []string{"serve"}, true, "", true},
		{"extra argument", []string{"--version", "extra"}, true, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			options, handled, err := commandLine(tc.args, &out)
			if handled != tc.handled || (err != nil) != tc.wantErr || !strings.Contains(out.String(), tc.want) {
				t.Fatalf("handled=%v, err=%v, output=%q", handled, err, out.String())
			}
			if tc.want == "" && out.Len() != 0 {
				t.Fatalf("unexpected stdout: %q", out.String())
			}
			if options.readOnly != (tc.name == "read-only") {
				t.Fatalf("read-only = %v", options.readOnly)
			}
		})
	}
}

func TestWebhookURLRedactionFlag(t *testing.T) {
	var out bytes.Buffer
	options, handled, err := commandLine([]string{"--read-only", "--webhook-url-redaction", "path+query"}, &out)
	if handled || err != nil || options.webhookURLRedaction != "path+query" || !options.readOnly || out.Len() > 0 {
		t.Fatalf("server options = %+v, handled = %t, error = %v", options, handled, err)
	}
	for _, invalid := range []string{"", "full"} {
		if _, handled, err = commandLine([]string{"--webhook-url-redaction=" + invalid}, &out); !handled || err == nil {
			t.Fatalf("invalid mode %q was accepted", invalid)
		}
	}
}

func TestOAuthConfiguration(t *testing.T) {
	values := map[string]string{"BITBUCKET_WORKSPACE": "ws", "BITBUCKET_OAUTH_CLIENT_ID": "key", "BITBUCKET_OAUTH_CLIENT_SECRET": "hidden"}
	lookup := func(name string) (string, bool) { value, ok := values[name]; return value, ok }
	cfg, err := configFromLookup(lookup)
	if err != nil || cfg.OAuthClientID != "key" || cfg.OAuthClientSecret != "hidden" || cfg.Email != "" || cfg.Token != "" {
		t.Fatal("OAuth should work without Basic credentials")
	}
	values["BITBUCKET_EMAIL"] = "email"
	values["BITBUCKET_API_TOKEN"] = "token"
	cfg, err = configFromLookup(lookup)
	if err != nil || cfg.Email != "" || cfg.Token != "" || cfg.OAuthClientID != "key" {
		t.Fatal("OAuth should override saved Basic credentials")
	}
	for _, key := range []string{"BITBUCKET_OAUTH_CLIENT_SECRET", "BITBUCKET_OAUTH_CLIENT_ID", "BITBUCKET_WORKSPACE"} {
		saved := values[key]
		delete(values, key)
		if _, err = configFromLookup(lookup); err == nil || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "hidden") {
			t.Fatalf("missing %s: %v", key, err)
		}
		values[key] = saved
	}
}
