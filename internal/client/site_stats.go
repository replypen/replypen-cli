package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// SiteStatsCounts are summed daily rollups (server: internal/api/site_stats.go). Visits are entry pageviews,
// EngagedMs is visible time; bot-flagged events count only under dim "bot".
type SiteStatsCounts struct {
	Views        int64 `json:"views"`
	Visits       int64 `json:"visits"`
	EngagedMs    int64 `json:"engaged_ms"`
	ConsentViews int64 `json:"consent_views"`
}

type SiteStatsKey struct {
	Key string `json:"key"`
	SiteStatsCounts
}

// SiteStatsConsented: month-wide distincts over consented events; nil for a non-month window or none counted.
type SiteStatsConsented struct {
	Users    int64 `json:"users"`
	Sessions int64 `json:"sessions"`
	Bounces  int64 `json:"bounces"`
}

type SiteStats struct {
	Project           string                    `json:"project"`
	Tenant            string                    `json:"tenant"`
	Site              string                    `json:"site"`
	Month             string                    `json:"month"`
	From              string                    `json:"from"`
	To                string                    `json:"to"`
	Timezone          string                    `json:"timezone"`
	DefinitionVersion string                    `json:"definition_version"`
	ClassifierVersion int                       `json:"classifier_version"`
	FirstEventDay     *string                   `json:"first_event_day"`
	Complete          bool                      `json:"complete"`
	Totals            SiteStatsCounts           `json:"totals"`
	Consented         *SiteStatsConsented       `json:"consented"`
	Dims              map[string][]SiteStatsKey `json:"dims"`
}

// SiteStats reads GET /api/v1/projects/{project}[/tenants/{tenant}]/site-stats. month is YYYY-MM; from/to
// (YYYY-MM-DD) apply only without it; "" everywhere = this month.
func (c *Client) SiteStats(ctx context.Context, project, tenant, site, month, from, to string) (*SiteStats, json.RawMessage, error) {
	if project == "" {
		return nil, nil, &APIError{Status: http.StatusBadRequest, Code: "PROJECT_REQUIRED", Message: "--project <project> is required for site stats"}
	}
	q := url.Values{}
	for k, v := range map[string]string{"site": site, "month": month, "from": from, "to": to} {
		if v != "" {
			q.Set(k, v)
		}
	}
	path := treePath(project, tenant, "/site-stats")
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, nil, err
	}
	var out SiteStats
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, raw, err
	}
	return &out, raw, nil
}
