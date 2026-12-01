package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// Scheduled chats on the dashboard plane, over the member's OAuth bearer. The server scopes every call
// to the caller's own schedules at that scope (project or tenant); anyone else's reads as 404.

func dashboardSchedulePath(project, tenant, id, leaf string) string {
	suffix := "/schedules"
	if id != "" {
		suffix += "/" + url.PathEscape(id)
	}
	return dashboardChatPath(project, tenant, suffix+leaf)
}

// DashboardSchedules lists the caller's schedules ({enabled, schedules}).
func (c *Client) DashboardSchedules(ctx context.Context, project, tenant string) (json.RawMessage, error) {
	return c.fetch(ctx, sendSpec{method: http.MethodGet, path: dashboardSchedulePath(project, tenant, "", "")})
}

// DashboardSchedule reads one schedule with its recent runs ({schedule, runs}).
func (c *Client) DashboardSchedule(ctx context.Context, project, tenant, id string) (json.RawMessage, error) {
	return c.fetch(ctx, sendSpec{method: http.MethodGet, path: dashboardSchedulePath(project, tenant, id, "")})
}

// DashboardScheduleUpdate applies a sparse edit (title, prompt, timezone, rules, enabled).
func (c *Client) DashboardScheduleUpdate(ctx context.Context, project, tenant, id string, patch map[string]any) (json.RawMessage, error) {
	body, err := json.Marshal(patch)
	if err != nil {
		return nil, err
	}
	return c.fetch(ctx, sendSpec{method: http.MethodPost, path: dashboardSchedulePath(project, tenant, id, ""), body: body})
}

// DashboardScheduleRun starts one run now ({run}); 409 SCHEDULE_BUSY while one is queued.
func (c *Client) DashboardScheduleRun(ctx context.Context, project, tenant, id string) (json.RawMessage, error) {
	return c.fetch(ctx, sendSpec{method: http.MethodPost, path: dashboardSchedulePath(project, tenant, id, "/run")})
}

// DashboardScheduleDelete removes a schedule; its generated conversations stay.
func (c *Client) DashboardScheduleDelete(ctx context.Context, project, tenant, id string) (json.RawMessage, error) {
	return c.fetch(ctx, sendSpec{method: http.MethodPost, path: dashboardSchedulePath(project, tenant, id, "/delete")})
}
