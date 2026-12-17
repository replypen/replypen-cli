package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// DatabaseCheckTarget is one planned change the check looked for.
type DatabaseCheckTarget struct {
	Table    string `json:"table"`
	Column   string `json:"column,omitempty"`
	RenameTo string `json:"rename_to,omitempty"`
}

// DatabaseCheckRef is one place naming a target (references) or a configured name the live schema
// lacks (missing). Location is a config key path, or file:line under the brain/mirror. Certainty
// "uncertain" (the table not named near the column) is listed to read, not counted as a reference.
type DatabaseCheckRef struct {
	Target    string `json:"target"`
	Source    string `json:"source"`
	DSNEnv    string `json:"dsn_env,omitempty"`
	Location  string `json:"location"`
	Certainty string `json:"certainty"`
}

// DatabaseCheckLive is whether one database's live schema could be read.
type DatabaseCheckLive struct {
	DSNEnv  string `json:"dsn_env"`
	Checked bool   `json:"checked"`
	Error   string `json:"error,omitempty"`
}

// DatabaseCheckResponse is GET /api/v1/databases/check.
type DatabaseCheckResponse struct {
	Project          string                `json:"project"`
	DSNEnv           string                `json:"dsn_env,omitempty"`
	Targets          []DatabaseCheckTarget `json:"targets"`
	References       []DatabaseCheckRef    `json:"references"`
	SourcesTruncated int                   `json:"sources_truncated"`
	// SourcesIncomplete: the server's source scan ran out of time or skipped a repository.
	SourcesIncomplete bool `json:"sources_incomplete,omitempty"`
	// Missing: configured names a run needs that the live schema lacks (blocking).
	Missing []DatabaseCheckRef `json:"missing"`
	// Warnings: absent names a run tolerates (exclusion, hide, masking entries): stale, fail-safe, never
	// blocking.
	Warnings []DatabaseCheckRef  `json:"warnings"`
	Live     []DatabaseCheckLive `json:"live"`
}

// DatabaseCheck asks what ReplyPen names among drops ("table.col" / "table") and renames
// ("table.old=new"), and checks the current config against the live schema. dsn "" = every database.
func (c *Client) DatabaseCheck(ctx context.Context, dsn string, drops, renames []string, project string) (*DatabaseCheckResponse, json.RawMessage, error) {
	q := url.Values{}
	if dsn != "" {
		q.Set("dsn", dsn)
	}
	for _, d := range drops {
		q.Add("drop", d)
	}
	for _, r := range renames {
		q.Add("rename", r)
	}
	if project != "" {
		q.Set("project", project)
	}
	path := "/api/v1/databases/check"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	return fetchBoth[DatabaseCheckResponse](ctx, c, http.MethodGet, path, nil)
}

// Blocking reports whether the check found something to fix first: an exact or likely reference, or a
// configured name a run needs that the live schema lacks. Warnings never block.
func (r *DatabaseCheckResponse) Blocking() bool {
	if len(r.Missing) > 0 {
		return true
	}
	for _, ref := range r.References {
		if ref.Certainty != "uncertain" {
			return true
		}
	}
	return false
}

// Complete reports whether every database's live schema was read and the source scan finished.
func (r *DatabaseCheckResponse) Complete() bool {
	if r.SourcesIncomplete {
		return false
	}
	for _, l := range r.Live {
		if !l.Checked {
			return false
		}
	}
	return true
}
