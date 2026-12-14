package main

import (
	"encoding/json"
	"testing"
)

func TestN1QLDSN(t *testing.T) {
	tests := []struct {
		in   string
		want string
		ok   bool
	}{
		{"n1ql://user:p@host:8093/bucket?network=external", "http://user:p@host:8093/bucket?network=external", true},
		{"n1qls://user:p@host:18093", "https://user:p@host:18093", true},
		{"https://host:18091", "https://host:18091", true},
		{"http://host:8093", "http://host:8093", true},
		{"postgres://host/db", "", false},
		{"clickhouse+http://host:8123", "", false},
	}
	for _, tt := range tests {
		got, ok := n1qlDSN(tt.in)
		if ok != tt.ok || got != tt.want {
			t.Errorf("n1qlDSN(%q) = %q, %v; want %q, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

func TestRedactURL(t *testing.T) {
	got := redactURL("https://admin:s3cret@host:18091/bucket?network=external")
	if want := "https://admin:REDACTED@host:18091/bucket?network=external"; got != want {
		t.Fatalf("redactURL() = %q, want %q", got, want)
	}
	plain := "https://host:18091"
	if redactURL(plain) != plain {
		t.Fatalf("redactURL changed a URL with no user info")
	}
}

func TestRedactSecret(t *testing.T) {
	msg := `connect failed for https://admin:s3cret@host and password s3cret`
	got := redactSecret(msg, "s3cret")
	if want := `connect failed for https://admin:REDACTED@host and password REDACTED`; got != want {
		t.Fatalf("redactSecret() = %q, want %q", got, want)
	}
}

func TestN1QLCreds(t *testing.T) {
	creds, err := n1qlCreds(`bob`, `a", "user": "root`)
	if err != nil {
		t.Fatal(err)
	}
	var parsed []struct {
		User string `json:"user"`
		Pass string `json:"pass"`
	}
	if err := json.Unmarshal([]byte(creds), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed) != 1 || parsed[0].User != "local:bob" || parsed[0].Pass != `a", "user": "root` {
		t.Fatalf("creds = %#v", parsed)
	}

	external, err := n1qlCreds("external:bob", "x")
	if err != nil {
		t.Fatal(err)
	}
	if external != `[{"user":"external:bob","pass":"x"}]` {
		t.Fatalf("external creds = %s", external)
	}
	empty, err := n1qlCreds("", "x")
	if err != nil || empty != "" {
		t.Fatalf("empty user creds = %q, err %v", empty, err)
	}
}

func TestN1QLFloat(t *testing.T) {
	tests := []struct {
		in      string
		field   string
		want    float64
		wantErr bool
	}{
		{`42`, "cnt", 42, false},
		{`1.5`, "cnt", 1.5, false},
		{`"7"`, "cnt", 7, false},
		{`{"doc_count":3}`, "doc_count", 3, false},
		{`{"doc_count":"3.5"}`, "doc_count", 3.5, false},
		{`null`, "cnt", 0, true},
		{``, "cnt", 0, true},
		{`{"other":1}`, "doc_count", 0, true},
		{`true`, "cnt", 0, true},
		{`"abc"`, "cnt", 0, true},
		{`not json`, "cnt", 0, true},
	}
	for _, tt := range tests {
		got, err := n1qlFloat([]byte(tt.in), tt.field)
		if tt.wantErr {
			if err == nil {
				t.Errorf("n1qlFloat(%q) err = nil, want error", tt.in)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("n1qlFloat(%q) = %v, %v; want %v", tt.in, got, err, tt.want)
		}
	}
}

func TestN1QLLabel(t *testing.T) {
	tests := []struct {
		in    string
		field string
		want  string
	}{
		{`"hello"`, "name", "hello"},
		{`42`, "name", "42"},
		{`null`, "name", ""},
		{`{"name":"abc","cnt":1}`, "name", "abc"},
		{`{"name":1}`, "name", "1"},
		{`true`, "name", "true"},
		{`plain`, "name", "plain"},
	}
	for _, tt := range tests {
		if got := n1qlLabel([]byte(tt.in), tt.field); got != tt.want {
			t.Errorf("n1qlLabel(%q, %q) = %q, want %q", tt.in, tt.field, got, tt.want)
		}
	}
}

func TestN1QLScalarString(t *testing.T) {
	if got := n1qlScalarString([]byte(`"hello"`)); got != "hello" {
		t.Fatalf("string scalar = %q", got)
	}
	if got := n1qlScalarString([]byte(`{"name":"abc"}`)); got != "abc" {
		t.Fatalf("one-key object = %q", got)
	}
	raw := `{"name":"abc","cnt":1}`
	if got := n1qlScalarString([]byte(raw)); got != raw {
		t.Fatalf("multi-key object = %q", got)
	}
	if got := n1qlScalarString([]byte(`null`)); got != "" {
		t.Fatalf("null scalar = %q", got)
	}
}
