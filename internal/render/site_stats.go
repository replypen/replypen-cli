package render

import (
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/replypen/replypen-cli/internal/client"
)

// siteStatsDims is the table order; the server may send more, -o json shows them all.
var siteStatsDims = []string{"channel", "landing", "path", "source", "campaign", "country", "region", "device", "bot"}

// SiteStats prints the window's totals, the consented overlay and the top keys per dimension.
func SiteStats(w io.Writer, s *client.SiteStats, limit int) {
	scope := s.Project
	if s.Tenant != "" {
		scope += "/" + s.Tenant
	}
	state := "complete"
	if !s.Complete {
		state = "INCOMPLETE"
	}
	_, _ = fmt.Fprintf(w, "Site stats %s %s  %s → %s (%s)  %s, %s\n", scope, s.Site, s.From, s.To, s.Timezone, state, s.DefinitionVersion)
	avg := "-"
	if s.Totals.Visits > 0 {
		avg = fmt.Sprintf("%ds", s.Totals.EngagedMs/s.Totals.Visits/1000)
	}
	_, _ = fmt.Fprintf(w, "visits %d  views %d  avg engaged/visit %s  consented views %d\n",
		s.Totals.Visits, s.Totals.Views, avg, s.Totals.ConsentViews)
	if c := s.Consented; c != nil {
		_, _ = fmt.Fprintf(w, "consented: users %d  sessions %d  bounces %d\n", c.Users, c.Sessions, c.Bounces)
	}
	for _, dim := range siteStatsDims {
		rows := s.Dims[dim]
		if len(rows) == 0 {
			continue
		}
		_, _ = fmt.Fprintf(w, "\n## %s\n", dim)
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "VISITS\tVIEWS\tENGAGED S\tKEY")
		for i, r := range rows {
			if limit > 0 && i == limit {
				break
			}
			_, _ = fmt.Fprintf(tw, "%d\t%d\t%d\t%s\n", r.Visits, r.Views, r.EngagedMs/1000, r.Key)
		}
		_ = tw.Flush()
	}
}
