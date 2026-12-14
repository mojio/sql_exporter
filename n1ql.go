package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"

	go_n1ql "github.com/couchbase/go_n1ql"
	"github.com/jmoiron/sqlx"
)

// n1qlMu serializes use of go_n1ql.QueryParams. That map is process-global, and
// jobs scrape connections in parallel, so each N1QL query installs its own
// creds for the duration of the driver's HTTP call.
var n1qlMu sync.Mutex

func init() {
	// Applied to every N1QL query. The driver has no per-connection timeout.
	_ = go_n1ql.SetQueryParams("timeout", "30s")
}

// n1qlDSN reports whether conn targets Couchbase N1QL and returns the http(s)
// URL the driver expects. n1ql:// is rewritten to http:// and n1qls:// to https://.
// Plain http and https URLs are also accepted: this exporter has no other driver
// that uses those schemes, and cluster endpoints (8091/18091) as well as query
// endpoints (8093/18093) are both valid.
func n1qlDSN(conn string) (string, bool) {
	switch {
	case strings.HasPrefix(conn, "n1qls://"):
		return "https://" + strings.TrimPrefix(conn, "n1qls://"), true
	case strings.HasPrefix(conn, "n1ql://"):
		return "http://" + strings.TrimPrefix(conn, "n1ql://"), true
	case strings.HasPrefix(conn, "https://"), strings.HasPrefix(conn, "http://"):
		return conn, true
	default:
		return "", false
	}
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	if _, ok := u.User.Password(); ok {
		u.User = url.UserPassword(u.User.Username(), "REDACTED")
	}
	return u.String()
}

func redactSecret(msg, secret string) string {
	if secret == "" || msg == "" {
		return msg
	}
	msg = strings.ReplaceAll(msg, secret, "REDACTED")
	msg = strings.ReplaceAll(msg, url.QueryEscape(secret), "REDACTED")
	return msg
}

func urlPassword(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return ""
	}
	password, _ := u.User.Password()
	return password
}

// n1qlCreds builds the legacy Couchbase "creds" parameter. Usernames without a
// domain are sent as local:<user>. A username that already contains a domain
// (for example external:user) is left unchanged. The password is JSON-encoded.
func n1qlCreds(user, password string) (string, error) {
	if user == "" {
		return "", nil
	}
	credUser := user
	if !strings.Contains(user, ":") {
		credUser = "local:" + user
	}
	payload, err := json.Marshal([]struct {
		User string `json:"user"`
		Pass string `json:"pass"`
	}{{User: credUser, Pass: password}})
	if err != nil {
		return "", err
	}
	return string(payload), nil
}

func (c *connection) applyN1QLCreds() error {
	if c.n1qlCreds == "" {
		return go_n1ql.UnsetQueryParams("creds")
	}
	return go_n1ql.SetQueryParams("creds", c.n1qlCreds)
}

// queryx runs query. N1QL credentials are installed only for this call because
// the driver reads them from global state while it builds the HTTP request.
func (c *connection) queryx(query string) (*sqlx.Rows, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("db connection not initialized")
	}
	if c.driver != "n1ql" {
		return c.conn.Queryx(query)
	}
	n1qlMu.Lock()
	defer n1qlMu.Unlock()
	if err := c.applyN1QLCreds(); err != nil {
		return nil, err
	}
	rows, err := c.conn.Queryx(query)
	if err != nil {
		return nil, fmt.Errorf("n1ql query: %s", redactSecret(err.Error(), urlPassword(c.url)))
	}
	return rows, nil
}

// n1qlFloat decodes a metric value from the go_n1ql driver.
// Multi-column rows arrive as a JSON scalar. A one-column row arrives as the
// whole result object, because the driver stores that object in its only column.
func n1qlFloat(raw []byte, field string) (float64, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return 0, fmt.Errorf("column %q is null", field)
	}
	if v, err := strconv.ParseFloat(string(raw), 64); err == nil {
		return v, nil
	}
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		v, err := strconv.ParseFloat(asString, 64)
		if err != nil {
			return 0, fmt.Errorf("column %q must be numeric, is %q", field, asString)
		}
		return v, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err == nil {
		inner, ok := obj[field]
		if !ok {
			return 0, fmt.Errorf("column %q is not in the N1QL row", field)
		}
		if bytes.Equal(bytes.TrimSpace(inner), raw) {
			return 0, fmt.Errorf("column %q must be numeric, is %s", field, raw)
		}
		return n1qlFloat(inner, field)
	}
	return 0, fmt.Errorf("column %q must be numeric, is %s", field, raw)
}

// n1qlLabel decodes a label value. See n1qlFloat for the one-column object shape.
func n1qlLabel(raw []byte, field string) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	if _, err := strconv.ParseFloat(string(raw), 64); err == nil || bytes.Equal(raw, []byte("true")) || bytes.Equal(raw, []byte("false")) {
		return string(raw)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err == nil {
		if inner, ok := obj[field]; ok && !bytes.Equal(bytes.TrimSpace(inner), raw) {
			return n1qlLabel(inner, field)
		}
	}
	return string(raw)
}

// n1qlScalarString decodes the single column returned by an iterator query.
func n1qlScalarString(raw []byte) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	if _, err := strconv.ParseFloat(string(raw), 64); err == nil || bytes.Equal(raw, []byte("true")) || bytes.Equal(raw, []byte("false")) {
		return string(raw)
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil && len(obj) == 1 {
		for _, inner := range obj {
			return n1qlScalarString(inner)
		}
	}
	return string(raw)
}
