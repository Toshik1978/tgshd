package config

import (
	"fmt"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v3"

	"github.com/Toshik1978/tgshd/pkg/health"
	"github.com/Toshik1978/tgshd/pkg/health/detail"
)

// problems accumulates validation failures of one entry.
type problems []string

func (p *problems) addf(format string, args ...any) {
	*p = append(*p, fmt.Sprintf(format, args...))
}

func (p *problems) reason() string {
	return strings.Join(*p, "; ")
}

func (p *problems) name(n string) {
	if !validName(n) {
		p.addf("name %q must match [a-z0-9-]+", n)
	}
}

func (p *problems) interval(key string, d Duration) {
	if d.Duration() < MinInterval {
		p.addf("%s %v must be at least %v", key, d.Duration(), MinInterval)
	}
}

func (p *problems) nonNegative(key string, d Duration) {
	if d < 0 {
		p.addf("%s %v must not be negative", key, d.Duration())
	}
}

func (p *problems) positive(key string, d Duration) {
	if d <= 0 {
		p.addf("%s %v must be greater than zero", key, d.Duration())
	}
}

// checkTimeout validates a per-check timeout: positive and at most
// health.MaxCheckTimeout, so it ends well inside the runner's run budget and
// a hung probe is judged Bad instead of abandoned.
func (p *problems) checkTimeout(key string, d Duration) {
	p.positive(key, d)

	if d.Duration() > health.MaxCheckTimeout {
		p.addf("%s %v must be at most %v", key, d.Duration(), health.MaxCheckTimeout)
	}
}

func (p *problems) atLeast(key string, v, lowest int) {
	if v < lowest {
		p.addf("%s %d must be at least %d", key, v, lowest)
	}
}

func (p *problems) required(key, v string) {
	if v == "" {
		p.addf("%s is required", key)
	}
}

func (p *problems) oneOf(key, v string, allowed ...string) {
	if !slices.Contains(allowed, v) {
		p.addf("%s %q must be one of %s", key, v, strings.Join(allowed, ", "))
	}
}

func (p *problems) common(c *Common) {
	p.interval("interval", c.Interval)
	p.nonNegative("threshold", c.Threshold)
	p.nonNegative("resolve_after", c.ResolveAfter)
	p.oneOf("mode", string(c.Mode), string(ModeTLG), string(ModeSMS), string(ModeTLGOrSMS))

	if c.SummaryGroup != "" && !validName(c.SummaryGroup) {
		p.addf("summary_group %q must match [a-z0-9-]+", c.SummaryGroup)
	}
}

func (p *problems) schedule(weekdayName, clock string) (time.Weekday, bool) {
	wd, ok := parseWeekday(weekdayName)
	if !ok {
		p.addf("weekday %q is not a day of the week", weekdayName)
	}

	if _, err := time.Parse("15:04", clock); err != nil {
		p.addf("time %q must be HH:MM", clock)
	}

	return wd, ok
}

func validName(n string) bool {
	if n == "" {
		return false
	}

	for _, c := range n {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}

	return true
}

func parseWeekday(s string) (time.Weekday, bool) {
	for d := time.Sunday; d <= time.Saturday; d++ {
		if strings.EqualFold(s, d.String()) {
			return d, true
		}
	}

	return time.Sunday, false
}

func sortedStrings(s []string) []string {
	slices.Sort(s)

	return s
}

func validateGeneral(g *General, p *problems) {
	p.required("state_dir", g.StateDir)
	p.required("heartbeat_file", g.HeartbeatFile)
	p.nonNegative("boot_grace", g.BootGrace)
	p.atLeast("concurrency", g.Concurrency, 1)
	p.positive("maintenance_max_hold", g.MaintenanceMaxHold)

	if g.TelegramFailingAfter.Duration() < time.Minute {
		p.addf("telegram_failing_after %v must be at least %v", g.TelegramFailingAfter.Duration(), time.Minute)
	}
}

func validateSummary(s *Summary, p *problems) {
	s.Weekday, _ = p.schedule(s.WeekdayName, s.Time)
}

// validateNetwork validates the network section. thresholdSet tells that the
// file sets a threshold: an absent one is one interval, so a single lost round
// heals by itself and an outage confirmed on the next cycle is real (FR-035).
func validateNetwork(n *Network, thresholdSet bool, p *problems) {
	if !thresholdSet {
		n.Threshold = n.Interval
	}
	p.common(&n.Common)

	if len(n.InternetTargets) == 0 {
		p.addf("internet_targets needs at least one address")
	}

	if slices.Contains(n.InternetTargets, "") {
		p.addf("internet_targets must not contain empty entries")
	}
}

func validateUPS(u *UPS, p *problems) {
	p.common(&u.Common)
}

func validateDisks(d *Disks, p *problems) {
	p.common(&d.Common)

	if d.WearPercent < 0 || d.WearPercent > 100 {
		p.addf("wear_percent %d must be within 0-100", d.WearPercent)
	}

	p.positive("selftest_max_age", d.SelftestMaxAge)

	if d.SpareFloorPercent < 0 || d.SpareFloorPercent > 100 {
		p.addf("spare_floor_percent %d must be within 0-100", d.SpareFloorPercent)
	}

	if d.ForceReadAfter.Duration() < time.Hour {
		p.addf("force_read_after %v must be at least 1h", d.ForceReadAfter.Duration())
	}

	if slices.Contains(d.IncludeSerials, "") {
		p.addf("include_serials must not contain empty entries")
	}

	validateCounterIDs(p, "extra_counters", d.ExtraCounters)

	for _, serial := range slices.Sorted(maps.Keys(d.ExtraCountersBySerial)) {
		if serial == "" {
			p.addf("extra_counters_by_serial must not have an empty serial key")
		}

		validateCounterIDs(p, "extra_counters_by_serial "+serial, d.ExtraCountersBySerial[serial])
	}
}

// validateCounterIDs requires every entry to be an ATA attribute id within 1-255.
func validateCounterIDs(p *problems, key string, ids []int) {
	for _, id := range ids {
		if id < 1 || id > 255 {
			p.addf("%s id %d must be within 1-255", key, id)
		}
	}
}

func validateTemperatures(t *Temperatures, p *problems) {
	p.common(&t.Common)

	for _, l := range []struct {
		key string
		v   int
	}{
		{"cpu", t.Limits.CPU},
		{"drive_nvme", t.Limits.DriveNVMe},
		{"drive_sata", t.Limits.DriveSATA},
		{"gpu", t.Limits.GPU},
		{"board", t.Limits.Board},
	} {
		validateLimit(p, "limits."+l.key, l.v)
	}

	for _, serial := range slices.Sorted(maps.Keys(t.LimitsBySerial)) {
		if serial == "" {
			p.addf("limits_by_serial must not have an empty serial key")
		}

		validateLimit(p, "limits_by_serial "+serial, t.LimitsBySerial[serial])
	}

	for i := range t.BoardSensors {
		validateBoardSensor(p, i, &t.BoardSensors[i], t.Limits.Board)
	}
}

// validateLimit requires a temperature limit within 0-150 degrees Celsius.
func validateLimit(p *problems, key string, v int) {
	if v < 0 || v > 150 {
		p.addf("%s %d must be within 0-150", key, v)
	}
}

// validateBoardSensor checks one board_sensors entry and fills a missing limit with
// the board limit.
func validateBoardSensor(p *problems, i int, b *BoardSensor, boardLimit int) {
	key := fmt.Sprintf("board_sensors[%d]", i)

	p.required(key+" chip", b.Chip)

	for _, g := range []struct{ key, pattern string }{{"chip", b.Chip}, {"label", b.Label}} {
		if _, err := path.Match(g.pattern, ""); err != nil {
			p.addf("%s %s %q is not a valid glob", key, g.key, g.pattern)
		}
	}

	if b.Limit == nil {
		// boardLimit is a copy, so entries never share one pointer.
		b.Limit = &boardLimit

		return
	}

	validateLimit(p, key+" limit", *b.Limit)
}

func validateKernel(k *Kernel, p *problems) {
	p.common(&k.Common)
}

func validateContainers(c *Containers, p *problems) {
	p.common(&c.Common)
}

func validateModemProbe(m *ModemProbe, p *problems) {
	p.required("phone_env", m.PhoneEnv)
	m.Weekday, _ = p.schedule(m.WeekdayName, m.Time)
	p.positive("reply_within", m.ReplyWithin)
	p.nonNegative("resolve_after", m.ResolveAfter)

	// A probe goes out once a week and may take reply_within to come back,
	// so a shorter silence would raise a problem every week.
	if floor := 7*day + m.ReplyWithin.Duration(); m.MaxSilence.Duration() <= floor {
		p.addf("max_silence %v must be longer than a week plus reply_within (%v)", m.MaxSilence.Duration(), floor)
	}
}

func validateHTTP(h *HTTP, node *yaml.Node, p *problems) {
	p.common(&h.Common)
	p.checkTimeout("timeout", h.Timeout)
	validateURL(p, "url", h.URL)

	if lo, hi := h.Status[0], h.Status[1]; lo < 100 || hi > 599 || lo > hi {
		p.addf("status %v must be an ascending range within 100-599", h.Status)
	}

	validateHTTPRouting(h, p)

	p.oneOf("auth_refusal", string(h.AuthRefusal), string(AuthRefusalDown), string(AuthRefusalCheckerError))
	validateHeaders(p, hasKey(node, "headers"), &h.Header, &h.Headers)
	validateOutputPattern(p, "expect_body", h.ExpectBody)
	validateOutputPattern(p, "forbid_body", h.ForbidBody)
	validateAuthRedirect(p, h)
	validateValue(p, h.Value, true)

	if h.DependsOn != "" {
		kind, name, ok := strings.Cut(h.DependsOn, "/")
		switch {
		case !ok || !slices.Contains(checkKinds(), kind) || !validName(name):
			p.addf("depends_on %q must look like kind/name with kind one of %s",
				h.DependsOn, strings.Join(checkKinds(), ", "))
		case kind == "disks" || kind == "temperatures":
			// Their conditions are per drive or sensor aspect, keyed with
			// three parts (disks/<serial>/<aspect>, temps/<chip>/<label>),
			// which no kind/name can name: the dependency would never apply.
			p.addf("depends_on %q cannot name a %s condition: they are per drive or sensor, not kind/name",
				h.DependsOn, kind)
		}
	}
}

// validateHeaders checks the legacy header and the headers list of one entry
// and folds the legacy form into the list, so consumers read headers only.
// listSet says whether the entry sets headers itself, even to an empty list.
func validateHeaders(p *problems, listSet bool, legacy **Header, list *[]Header) {
	switch {
	case *legacy != nil && listSet:
		p.addf("header and headers are mutually exclusive")

		return
	case listSet && len(*list) == 0:
		p.addf("headers must not be empty")

		return
	}

	if *legacy != nil {
		validateHeader(p, "header", *legacy)
		*list = []Header{**legacy}
		*legacy = nil

		return
	}

	seen := make(map[string]bool, len(*list))

	for i := range *list {
		h := &(*list)[i]
		label := fmt.Sprintf("headers[%d]", i)
		validateHeader(p, label, h)

		key := strings.ToLower(h.Name)
		if h.Name != "" && seen[key] {
			p.addf("%s.name %q repeats an earlier header", label, h.Name)
		}

		seen[key] = true
	}
}

func validateHeader(p *problems, label string, h *Header) {
	p.required(label+".name", h.Name)
	p.required(label+".value_env", h.ValueEnv)

	if h.Name != "" && !headerToken(h.Name) {
		p.addf("%s.name %q must be an HTTP header name (RFC 7230 token)", label, h.Name)
	}

	// The value is not repeated: the prefix is part of the header value.
	if strings.ContainsFunc(h.Prefix, func(r rune) bool { return r != '\t' && unicode.IsControl(r) }) {
		p.addf("%s.prefix contains a control character", label)
	}

	if slices.Contains(h.Placeholders, "") {
		p.addf("%s.placeholders must not contain empty entries", label)
	}
}

// headerToken reports whether s is an RFC 7230 token, the only valid form of
// an HTTP header name.
func headerToken(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", r):
		default:
			return false
		}
	}

	return s != ""
}

// validateAuthRedirect checks the auth_redirect pattern: it must be a host or
// *.host pattern that does not match the entry's own url host.
func validateAuthRedirect(p *problems, h *HTTP) {
	if h.AuthRedirect == "" {
		return
	}

	if !validHostPattern(h.AuthRedirect) {
		p.addf("auth_redirect %q must be a host or *.host pattern", h.AuthRedirect)

		return
	}

	if u, err := url.Parse(h.URL); err == nil && MatchHost(h.AuthRedirect, u.Hostname()) {
		p.addf("auth_redirect %q matches the url host itself", h.AuthRedirect)
	}
}

func validateHTTPRouting(h *HTTP, p *problems) {
	if h.ConnectTo != "" && h.DoH != "" {
		p.addf("connect_to and doh are mutually exclusive")
	}

	if h.DoH != "" {
		validateURL(p, "doh", h.DoH)

		h.NeedsInternet = true
	}
}

func checkKinds() []string {
	return []string{
		"network", "ups", "disks", "temperatures", "kernel", "containers",
		"http", "freshness", "command", "modem_probe",
	}
}

func validateURL(p *problems, key, raw string) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		// The value is not repeated: its userinfo or query may be secret, and
		// entry errors are pushed to Telegram and email.
		p.addf("%s must be an http or https URL", key)
	}
}

func validateFreshness(f *Freshness, node *yaml.Node, p *problems) {
	p.common(&f.Common)
	p.oneOf("content", string(f.Content), string(ContentEpoch), string(ContentMtime))
	p.positive("max_age", f.MaxAge)
	p.nonNegative("future_tolerance", f.FutureTolerance)

	if (f.Path == "") == (f.URL == "") {
		p.addf("freshness needs exactly one of path or url")
	}

	validateFreshnessURL(f, hasKey(node, "timeout"), hasKey(node, "headers"), p)
}

// validateFreshnessURL checks the keys that only a URL stamp uses. timeoutSet
// says whether the entry sets timeout itself, even to its default.
func validateFreshnessURL(f *Freshness, timeoutSet, headersSet bool, p *problems) {
	if f.URL == "" {
		if timeoutSet {
			p.addf("timeout is only valid with url")
		}

		if f.Header != nil {
			p.addf("header is only valid with url")
		}

		if headersSet {
			p.addf("headers is only valid with url")
		}

		return
	}

	validateURL(p, "url", f.URL)

	if f.Content != ContentEpoch {
		p.addf("url requires content: epoch")
	}

	p.checkTimeout("timeout", f.Timeout)
	validateHeaders(p, headersSet, &f.Header, &f.Headers)
}

func validateCommand(c *Command, p *problems) {
	p.common(&c.Common)
	p.checkTimeout("timeout", c.Timeout)
	p.oneOf("report", string(c.Report), string(ReportJournal), string(ReportAlert))

	if len(c.Run) == 0 || c.Run[0] == "" {
		p.addf("run needs a non-empty argv")
	}

	p.oneOf("timeout_verdict", string(c.TimeoutVerdict), string(TimeoutBroken), string(TimeoutUnreadable))
	validateOutputPattern(p, "expect_output", c.ExpectOutput)
	validateOutputPattern(p, "forbid_output", c.ForbidOutput)
	validateValue(p, c.Value, false)

	if c.Fix != nil {
		validateFix(c.Fix, p)
	}
}

// validateValue checks an optional value block and defaults its non_numeric
// when a limit is set. allowPath says whether the entry kind reads JSON
// (http); a command cannot. Every other rule belongs to detail.New, which
// names the key in its error.
func validateValue(p *problems, v *Value, allowPath bool) {
	if v == nil {
		return
	}

	if v.Path != "" && !allowPath {
		p.addf("value.path is only for http entries; use value.capture")

		return
	}

	if _, err := detail.New(v.DetailConfig(), nil); err != nil {
		p.addf("%v", err)

		return
	}

	if v.NonNumeric == "" && (v.Above != nil || v.Below != nil) {
		v.NonNumeric = NonNumericIgnore
	}
}

// validateOutputPattern requires a non-empty pattern to compile as Go RE2.
func validateOutputPattern(p *problems, key, pattern string) {
	if pattern == "" {
		return
	}

	if _, err := regexp.Compile(pattern); err != nil {
		p.addf("%s is not a valid regular expression: %v", key, err)
	}
}

func validateFix(f *Fix, p *problems) {
	d := defaultFix()
	f.After = cmpDefault(f.After, d.After)
	f.MaxPerHour = cmpDefault(f.MaxPerHour, d.MaxPerHour)

	if f.GraceAfterStart == 0 {
		f.GraceAfterStart = d.GraceAfterStart
	}

	p.atLeast("fix.after", f.After, 1)
	p.atLeast("fix.max_per_hour", f.MaxPerHour, 1)
	p.nonNegative("fix.grace_after_start", f.GraceAfterStart)

	if len(f.Run) > 0 && f.Run[0] == "" {
		p.addf("fix.run needs a non-empty argv[0]")
	}

	if (f.RestartContainer == "") == (len(f.Run) == 0) {
		p.addf("fix needs exactly one of restart_container or run")
	}
}

func cmpDefault(v, def int) int {
	if v == 0 {
		return def
	}

	return v
}

func validateMemory(m *Memory, p *problems) {
	p.interval("interval", m.Interval)
	p.nonNegative("threshold", m.Threshold)
	p.nonNegative("resolve_after", m.ResolveAfter)
	p.oneOf("mode", string(m.Mode), string(ModeTLG), string(ModeSMS), string(ModeTLGOrSMS))

	p.percent("warn_available_percent", m.WarnAvailablePercent, 99)
	p.percent("warn_swap_percent", m.WarnSwapPercent, 100)
	p.percent("warn_pressure_percent", m.WarnPressurePercent, 100)
	p.durationRange("growth_window", m.GrowthWindow, 10*time.Minute, 24*time.Hour)
	validateMemoryNames(p, "growth_exclude", m.GrowthExclude)
	validateMemoryNames(p, "audit_exclude", m.AuditExclude)

	g := &m.Guard
	p.oneOf("intervene", string(g.Intervene), string(InterveneOff), string(InterveneReport), string(InterveneAct))
	validateMemoryNames(p, "never_touch", g.NeverTouch)
	p.percent("danger_available_percent", g.DangerAvailablePercent, 50)
	p.percent("danger_pressure_percent", g.DangerPressurePercent, 100)

	if g.DangerAvailablePercent >= m.WarnAvailablePercent {
		hint := ""
		if g.DangerAvailablePercent == defaultDangerAvailablePercent {
			hint = fmt.Sprintf(
				" (danger_available_percent defaults to %d; lower it too)",
				defaultDangerAvailablePercent,
			)
		}
		p.addf("danger_available_percent %d must be below warn_available_percent %d%s",
			g.DangerAvailablePercent, m.WarnAvailablePercent, hint)
	}

	p.durationRange("danger_for", g.DangerFor, 5*time.Second, 5*time.Minute)
	p.durationRange("culprit_window", g.CulpritWindow, time.Minute, time.Hour)
	p.nonNegative("repeat_window", g.RepeatWindow)
	p.durationRange("recovery_window", g.RecoveryWindow, 30*time.Second, 30*time.Minute)
	p.durationRange("action_timeout", g.ActionTimeout, 10*time.Second, 5*time.Minute)
	p.oneOf("failed_mode", string(g.FailedMode), string(ModeTLG), string(ModeSMS), string(ModeTLGOrSMS))
}

// percent requires a percentage within 1-hi.
func (p *problems) percent(key string, v, hi int) {
	if v < 1 || v > hi {
		p.addf("%s %d must be within 1-%d", key, v, hi)
	}
}

func (p *problems) durationRange(key string, d Duration, lo, hi time.Duration) {
	if d.Duration() < lo || d.Duration() > hi {
		p.addf("%s %v must be within %v-%v", key, d.Duration(), lo, hi)
	}
}

// validateMemoryNames requires non-empty container or systemd unit names or
// valid path.Match globs, as containers.exclude does. never_touch is a safety
// list, so a malformed pattern is rejected rather than left to match nothing.
func validateMemoryNames(p *problems, key string, names []string) {
	for _, n := range names {
		if n == "" {
			p.addf("%s entry must not be empty", key)
			continue
		}
		if _, err := path.Match(n, ""); err != nil {
			p.addf("%s entry %q is not a valid pattern: %v", key, n, err)
		}
	}
}
