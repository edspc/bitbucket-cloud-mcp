package main

import (
	"os"
	"testing"
)

func clearPolicyEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"BITBUCKET_LOCAL_BROWSER", "BITBUCKET_ENABLE_API_PROXY", "BITBUCKET_READ_ONLY", "BITBUCKET_ALLOWED_REPOS", "BITBUCKET_ALLOWED_PROJECTS", "BITBUCKET_ALLOWED_REFS", "BITBUCKET_ALLOWED_TOOLS", "BITBUCKET_CONFIRM_TOOLS", webhookRedactionEnv} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWebhookURLRedactionEnv(t *testing.T) {
	clearPolicyEnv(t)
	for _, mode := range []string{"query", "path+query", "", "off"} {
		t.Setenv(webhookRedactionEnv, mode)
		policy, err := policyFromEnv()
		if mode == "" || mode == "off" {
			if err == nil {
				t.Fatalf("accepted invalid mode %q", mode)
			}
		} else if err != nil || policy.WebhookURLRedaction != mode {
			t.Fatalf("mode %q: %+v, %v", mode, policy, err)
		}
	}
}

func TestAPIProxyEnvRequiresExplicitOptIn(t *testing.T) {
	clearPolicyEnv(t)
	p, err := policyFromEnv()
	if err != nil || p.APIProxyEnabled {
		t.Fatalf("default proxy enabled: %+v %v", p, err)
	}
	for _, value := range []string{"true", "false", "invalid", ""} {
		t.Setenv("BITBUCKET_ENABLE_API_PROXY", value)
		p, err = policyFromEnv()
		if value == "invalid" || value == "" {
			if err == nil {
				t.Fatalf("accepted %q", value)
			}
		} else if err != nil || p.APIProxyEnabled != (value == "true") {
			t.Fatalf("proxy %q: %+v %v", value, p, err)
		}
	}
}

func TestPolicyEnvDistinguishesUnsetAndDenyAll(t *testing.T) {
	clearPolicyEnv(t)
	p, err := policyFromEnv()
	if err != nil || p.Repositories != nil || p.Projects != nil || p.Refs != nil || p.Tools != nil {
		t.Fatalf("unset: %+v %v", p, err)
	}
	t.Setenv("BITBUCKET_ALLOWED_REPOS", `[]`)
	t.Setenv("BITBUCKET_ALLOWED_PROJECTS", `["APP","{project-id}"]`)
	t.Setenv("BITBUCKET_ALLOWED_REFS", `["branch:main","tag:v1"]`)
	t.Setenv("BITBUCKET_ALLOWED_TOOLS", `["run_pipeline"]`)
	p, err = policyFromEnv()
	if err != nil || p.Repositories == nil || len(p.Repositories) != 0 || len(p.Projects) != 2 || p.Projects[0] != "APP" || p.Projects[1] != "{project-id}" || len(p.Refs) != 2 || len(p.Tools) != 1 {
		t.Fatalf("configured: %+v %v", p, err)
	}
	t.Setenv("BITBUCKET_ALLOWED_PROJECTS", `[]`)
	p, err = policyFromEnv()
	if err != nil || p.Projects == nil || len(p.Projects) != 0 {
		t.Fatalf("empty project list: %+v %v", p, err)
	}
}

func TestPolicyEnvRejectsMalformedValues(t *testing.T) {
	for _, name := range []string{"BITBUCKET_ALLOWED_REPOS", "BITBUCKET_ALLOWED_PROJECTS", "BITBUCKET_ALLOWED_REFS", "BITBUCKET_ALLOWED_TOOLS", "BITBUCKET_CONFIRM_TOOLS"} {
		for _, value := range []string{"", `null`, `"repo-a"`, `[123]`, `[""]`, `[" main "]`, `invalid`} {
			t.Run(name+value, func(t *testing.T) {
				clearPolicyEnv(t)
				t.Setenv(name, value)
				if _, err := policyFromEnv(); err == nil {
					t.Fatalf("accepted malformed %s", name)
				}
			})
		}
	}
}

func TestConfirmationToolsEnv(t *testing.T) {
	clearPolicyEnv(t)
	p, err := policyFromEnv()
	if err != nil || p.ConfirmationTools != nil {
		t.Fatalf("default: %+v %v", p, err)
	}
	t.Setenv("BITBUCKET_CONFIRM_TOOLS", `[]`)
	p, err = policyFromEnv()
	if err != nil || p.ConfirmationTools == nil || len(p.ConfirmationTools) != 0 {
		t.Fatalf("empty defaults: %+v %v", p, err)
	}
	t.Setenv("BITBUCKET_CONFIRM_TOOLS", `["run_pipeline","get_pipeline"]`)
	p, err = policyFromEnv()
	if err != nil || len(p.ConfirmationTools) != 2 {
		t.Fatalf("configured: %+v %v", p, err)
	}
}

func TestToolListsAcceptEmptyAndWildcard(t *testing.T) {
	for _, value := range []string{`[]`, `["*"]`, `["get_pipeline","*"]`} {
		t.Run(value, func(t *testing.T) {
			clearPolicyEnv(t)
			t.Setenv("BITBUCKET_ALLOWED_TOOLS", value)
			t.Setenv("BITBUCKET_CONFIRM_TOOLS", value)
			p, err := policyFromEnv()
			if err != nil {
				t.Fatal(err)
			}
			if p.Tools == nil || p.ConfirmationTools == nil {
				t.Fatalf("lists not parsed: %+v", p)
			}
			if value != `[]` && (p.Tools[len(p.Tools)-1] != "*" || p.ConfirmationTools[len(p.ConfirmationTools)-1] != "*") {
				t.Fatalf("wildcard not preserved: %+v", p)
			}
		})
	}
}

func TestToolRulesConfiguration(t *testing.T) {
	for _, value := range []string{
		`["get_pipeline@repo-a","!delete_variable@repo-b"]`,
		`["*","!delete_variable@repo-a"]`, `["!delete_variable"]`, `["*@repo-a","!*@repo-b"]`,
	} {
		clearPolicyEnv(t)
		t.Setenv("BITBUCKET_ALLOWED_TOOLS", value)
		if _, err := policyFromEnv(); err != nil {
			t.Fatalf("valid tool rules rejected: %s, %v", value, err)
		}
	}
	for _, rule := range invalidToolRules() {
		t.Run(rule, func(t *testing.T) {
			clearPolicyEnv(t)
			t.Setenv("BITBUCKET_ALLOWED_TOOLS", `["`+rule+`"]`)
			if _, err := policyFromEnv(); err == nil {
				t.Fatal("malformed tool rule accepted from environment")
			}
		})
	}
}

func invalidToolRules() []string {
	return []string{"!", "!!get_pipeline", "get_*", "get_pipeline@", "@repo-a", "get_pipeline@../repo-a", "get_pipeline@repo/a", "get_pipeline@..", "get_pipeline@*", "get_pipeline@repo-a@repo-b", "get_pipeline@ repo-a", "! get_pipeline"}
}

func TestReadOnlyEnvironment(t *testing.T) {
	clearPolicyEnv(t)
	for _, value := range []string{"true", "false", "invalid", ""} {
		t.Setenv("BITBUCKET_READ_ONLY", value)
		policy, err := policyFromEnv()
		switch value {
		case "true", "false":
			if err != nil || policy.ReadOnly != (value == "true") {
				t.Fatalf("%q: %+v, %v", value, policy, err)
			}
		default:
			if err == nil {
				t.Fatalf("accepted %q", value)
			}
		}
	}
}
