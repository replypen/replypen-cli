package cli

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/replypen/replypen-cli/internal/render"
)

// newSiteCmd builds `rp project site domain add|status|rm <host>`: put a ReplyPen-hosted website on its tenant's
// own hostname. The tenant adds one CNAME at its own DNS host; rerun `add` until it reports live.
func newSiteCmd(e *env) *cobra.Command {
	site := &cobra.Command{Use: "site", Short: "ReplyPen-hosted websites (--tenant for a tenant's site)"}
	domain := &cobra.Command{
		Use:   "domain",
		Short: "Connect a website to its own hostname (www.example.be): add, status, rm",
		Long: "add connects the hostname and prints the one DNS record the domain owner adds; rerun add until it\n" +
			"reports live: true, which also moves ReplyPen's live address to it (status only reads). Project admins\n" +
			"only. The bare domain cannot point here: forward it to the www name at the registrar. rm disconnects it.",
	}
	var mirror string
	for _, v := range []struct{ verb, short string }{
		{"add", "Connect (idempotent: rerun = advance + status)"},
		{"status", "Show where the hostname stands (changes nothing)"},
		{"rm", "Disconnect the hostname"},
	} {
		verb := v.verb
		domain.AddCommand(&cobra.Command{
			Use:   verb + " <host>",
			Short: v.short,
			Args:  cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				c, err := e.newClient()
				if err != nil {
					return err
				}
				if err := e.resolvePinnedProject(c); err != nil {
					return err
				}
				raw, err := c.SiteDomain(e.ctx(), verb, e.scopeProject(), e.scopeTenant(), strings.TrimSpace(args[0]), mirror)
				if err != nil {
					return err
				}
				if e.jsonOut() {
					return e.renderJSONInline(raw)
				}
				render.Item(e.out, asItem(raw))
				return nil
			},
		})
	}
	domain.PersistentFlags().StringVar(&mirror, "mirror", "site", "website mirror name")
	site.AddCommand(domain, newSiteStatsCmd(e))
	return site
}

// newSiteStatsCmd builds `rp project site stats`: ReplyPen's own visitor statistics of one website mirror,
// summed server-side from daily rollups. -o json is the raw response (the findability report reads it).
func newSiteStatsCmd(e *env) *cobra.Command {
	var mirror, month, from, to string
	var limit int
	cmd := &cobra.Command{
		Use:   "stats",
		Short: "Visitor statistics of the website (ReplyPen collector): visits, views, engaged time, channels",
		Long: "Views, visits (entry pageviews) and visible time for --month YYYY-MM (default: this month) or --from/--to\n" +
			"(YYYY-MM-DD, Brussels days, --to exclusive), per page, landing page, channel, source, campaign, country,\n" +
			"region and device; users, sessions and bounces from consented visitors only (month windows). complete:\n" +
			"false means the window is still open or collection started inside it. Read access on the scope.",
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			c, err := e.newClient()
			if err != nil {
				return err
			}
			if err := e.resolvePinnedProject(c); err != nil {
				return err
			}
			st, raw, err := c.SiteStats(e.ctx(), e.scopeProject(), e.scopeTenant(), mirror, month, from, to)
			if err != nil {
				return err
			}
			if e.jsonOut() {
				// Inline, never spilled: the monthly report parses this stdout as one document.
				return e.renderJSONInline(raw)
			}
			render.SiteStats(e.out, st, limit)
			return nil
		},
	}
	cmd.Flags().StringVar(&mirror, "site", "", "website mirror name (default: the scope's only website mirror, else site)")
	cmd.Flags().StringVar(&month, "month", "", "calendar month, YYYY-MM (default: this month)")
	cmd.Flags().StringVar(&from, "from", "", "first day, YYYY-MM-DD (with --to, instead of --month)")
	cmd.Flags().StringVar(&to, "to", "", "day after the last, YYYY-MM-DD")
	cmd.Flags().IntVar(&limit, "limit", 10, "rows per dimension in the table (0 = all)")
	return cmd
}
