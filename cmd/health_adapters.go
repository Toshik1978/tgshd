package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	netmail "net/mail"
	"net/netip"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/Toshik1978/tgshd/pkg/command"
	"github.com/Toshik1978/tgshd/pkg/health"
	"github.com/Toshik1978/tgshd/pkg/health/check/network"
	"github.com/Toshik1978/tgshd/pkg/health/check/ups"
	hcfg "github.com/Toshik1978/tgshd/pkg/health/config"
	"github.com/Toshik1978/tgshd/pkg/health/detail"
	"github.com/Toshik1978/tgshd/pkg/health/notify"
	"github.com/Toshik1978/tgshd/pkg/host/lockfile"
	"github.com/Toshik1978/tgshd/pkg/host/sysfs"
	"github.com/Toshik1978/tgshd/pkg/mail"
	"github.com/Toshik1978/tgshd/pkg/ping"
	"github.com/Toshik1978/tgshd/pkg/power"
	"github.com/Toshik1978/tgshd/pkg/telegram/route"
)

const (
	// fallbackHostName prefixes health messages when the host name is unknown.
	fallbackHostName = "tgshd"
	// upsCheckName is the name of the UPS check (its keys are ups/<name>).
	upsCheckName = "ups"
	// smsSendTimeout bounds one gammu outbox insert: the runner bounds only
	// the sends of a tick (by its deadline), not a push made between ticks.
	smsSendTimeout = 30 * time.Second
)

// delivery holds the channels health messages go out on. sms and mailer are
// nil interfaces when not configured.
type delivery struct {
	telegram notify.TelegramSender
	sms      notify.Sender
	mailer   notify.Mailer
	errors   []startError
}

// newDelivery builds the Telegram sender (to the main chat), the SMS sender
// (gammu and BOT_SMS_PHONE both set) and the mailer (BOT_SMTP_ADDR set and
// valid; an invalid SMTP setup is a start error and email stays off).
func newDelivery(cfg *config, topics route.Topics, publisher command.Publisher, gammu command.SmsSender) delivery {
	d := delivery{telegram: telegramSender{publisher: publisher, chatID: cfg.ChatID, topics: topics}}
	if s := newSMSSender(gammu, cfg.SMSPhone); s != nil {
		d.sms = s
	}
	if cfg.SMTP.Enabled() {
		if err := validateSMTP(cfg.SMTP); err != nil {
			d.errors = append(d.errors, startError{"health/smtp/config", "email disabled: " + err.Error()})
		} else {
			d.mailer = mail.NewSender(cfg.SMTP, nil, nil)
		}
	}

	return d
}

// validateSMTP checks the relay settings: BOT_SMTP_FROM and BOT_SMTP_TO are
// required with BOT_SMTP_ADDR, and all three must parse.
func validateSMTP(c mail.Config) error {
	if !c.Enabled() {
		return nil
	}
	if _, _, err := net.SplitHostPort(c.Addr); err != nil {
		return fmt.Errorf("BOT_SMTP_ADDR must be host:port: %w", err)
	}
	if c.From == "" {
		return errors.New("BOT_SMTP_FROM is required with BOT_SMTP_ADDR")
	}
	if c.To == "" {
		return errors.New("BOT_SMTP_TO is required with BOT_SMTP_ADDR")
	}
	if _, err := netmail.ParseAddress(c.From); err != nil {
		return fmt.Errorf("BOT_SMTP_FROM: %w", err)
	}
	if _, err := netmail.ParseAddressList(c.To); err != nil {
		return fmt.Errorf("BOT_SMTP_TO: %w", err)
	}

	return nil
}

// telegramSender sends health messages to the main chat and its topics. The publisher's
// Telegram client carries its own timeout (telegramTimeout).
type telegramSender struct {
	publisher command.Publisher
	chatID    int64
	topics    route.Topics
}

// Send implements notify.TelegramSender: the route resolves to the main chat,
// its topic's thread and its silence.
func (s telegramSender) Send(ctx context.Context, r route.Route, text string) error {
	if err := s.publisher.Publish(ctx, s.topics.Resolve(s.chatID, r), text); err != nil {
		return fmt.Errorf("send health message to telegram: %w", err)
	}

	return nil
}

// smsSender sends health messages to the operator's phone through the gammu
// outbox, each send bounded by smsSendTimeout.
type smsSender struct {
	sender boundedSMS
	phone  string
}

// newSMSSender returns nil unless both the gammu backend and the phone are set.
func newSMSSender(sender command.SmsSender, phone string) *smsSender {
	if sender == nil || phone == "" {
		return nil
	}

	return &smsSender{sender: boundedSMS{sender: sender}, phone: phone}
}

// Send implements notify.Sender.
func (s *smsSender) Send(ctx context.Context, text string) error {
	return s.sender.Publish(ctx, s.phone, text)
}

// heartbeatFile is the heartbeat path as a runner.Heartbeat.
type heartbeatFile string

// WriteTick implements runner.Heartbeat.
func (h heartbeatFile) WriteTick(now time.Time) error {
	if err := lockfile.WriteTick(string(h), now); err != nil {
		return fmt.Errorf("write heartbeat %s: %w", string(h), err)
	}

	return nil
}

// maintenanceFile is the maintenance lock path as a runner.Maintenance.
type maintenanceFile string

// MaintenanceHeld implements runner.Maintenance.
func (m maintenanceFile) MaintenanceHeld() (bool, error) {
	held, err := lockfile.MaintenanceHeld(string(m))
	if err != nil {
		return false, fmt.Errorf("probe maintenance lock %s: %w", string(m), err)
	}

	return held, nil
}

// upsReader is the NUT status read of pkg/power.
type upsReader interface {
	Status(ctx context.Context) (power.Status, error)
}

// upsSource adapts pkg/power to the UPS check's source.
type upsSource struct {
	reader upsReader
}

// Status implements ups.Source.
func (s upsSource) Status(ctx context.Context) (ups.Status, error) {
	st, err := s.reader.Status(ctx)
	if err != nil {
		return ups.Status{}, fmt.Errorf("read ups status: %w", err)
	}

	return ups.Status{State: st.State, Charge: st.Charge, Voltage: st.Voltage}, nil
}

// networkChecks provides the network check when its section is present.
func networkChecks(hs *healthSetup, gateway *sysfs.Reader, logger *zap.Logger) checkSet {
	if hs.Config == nil || hs.Config.Network == nil {
		return checkSet{}
	}

	return buildNetworkCheck(hs.Config.Network, gatewaySource{gateway}, ping.New(logger))
}

// gatewaySource adapts *sysfs.Reader to network.GatewaySource: no usable
// default route is network.ErrNoRoute (the router down), while a route table
// that cannot be read stays a plain error (unreadable).
type gatewaySource struct {
	reader *sysfs.Reader
}

// DefaultGateway implements network.GatewaySource.
func (g gatewaySource) DefaultGateway() (netip.Addr, error) {
	gw, err := g.reader.DefaultGateway()
	if errors.Is(err, sysfs.ErrNoDefaultGateway) {
		return netip.Addr{}, fmt.Errorf("%w: %w", network.ErrNoRoute, err)
	}
	if err != nil {
		return netip.Addr{}, fmt.Errorf("read default gateway: %w", err)
	}

	return gw, nil
}

// buildNetworkCheck builds the network check from its section.
func buildNetworkCheck(n *hcfg.Network, gateway network.GatewaySource, pinger network.Pinger) checkSet {
	chk := network.New(gateway, pinger, n.InternetTargets)

	return checkSet{Checks: []health.Check{newCheck(network.Name, n.Common, chk.Run)}}
}

// upsChecks provides the UPS check when its section is present. It reads NUT
// through its own pkg/power instance, so a /power read in flight never makes
// the check's read fail.
func upsChecks(hs *healthSetup, cfg *config, logger *zap.Logger) checkSet {
	if hs.Config == nil || hs.Config.UPS == nil {
		return checkSet{}
	}
	p := power.New(logger, cfg.NutIP, cfg.NutName, cfg.NutUser, cfg.NutPassword)

	return buildUPSCheck(hs.Config.UPS, p.Valid(), p, cfg.NutName)
}

// buildUPSCheck builds the UPS check; without a complete BOT_NUT_* setup it
// is not run and a start error says why.
func buildUPSCheck(u *hcfg.UPS, configured bool, reader upsReader, name string) checkSet {
	if !configured {
		return checkSet{Errors: []startError{{
			Key:  upsCheckName + "/config/missing",
			Text: "the ups check needs BOT_NUT_IP, BOT_NUT_NAME, BOT_NUT_USER and BOT_NUT_PASS; it is not run",
		}}}
	}
	chk := ups.New(upsSource{reader: reader}, name)

	return checkSet{Checks: []health.Check{newCheck(upsCheckName, u.Common, chk.Run)}}
}

// newMasker builds the masker that hides every secret value in alert details.
func newMasker(hs *healthSetup) *detail.Masker {
	return detail.NewMasker(secretValues(os.Getenv, hs.Config))
}

// The kinds of the secret tag on config fields.
const (
	secretPlain = "true"
	secretToken = "token"
	secretDSN   = "dsn"
)

// secretEnv is one daemon variable that holds a secret, with its tag kind.
type secretEnv struct {
	name, kind string
}

// secretEnvs lists the variables of the struct type t (nested structs
// included) whose fields are tagged secret, so a secret added to config is
// masked without a second list to keep in step.
func secretEnvs(t reflect.Type) []secretEnv {
	var out []secretEnv

	for f := range t.Fields() {
		if f.Type.Kind() == reflect.Struct {
			out = append(out, secretEnvs(f.Type)...)

			continue
		}

		kind, ok := f.Tag.Lookup("secret")
		if !ok {
			continue
		}

		name, _, _ := strings.Cut(f.Tag.Get("env"), ",")
		out = append(out, secretEnv{name: name, kind: kind})
	}

	return out
}

// secretValues collects the values of the daemon's secret variables and of
// every variable the health configuration references, skipping empty ones. A
// bot token contributes its part after the colon and a gammu DSN its
// password, so a detail echoing only that part is masked. cfg may be nil.
func secretValues(getenv func(string) string, cfg *hcfg.Config) []string {
	envs := secretEnvs(reflect.TypeFor[config]())
	if cfg != nil {
		for _, name := range cfg.SecretEnvs() {
			envs = append(envs, secretEnv{name: name, kind: secretPlain})
		}
	}

	var values []string
	for _, e := range envs {
		v := getenv(e.name)
		if v == "" {
			continue
		}
		values = append(values, v)
		values = append(values, secretParts(e.kind, v)...)
	}

	if cfg != nil {
		for i := range cfg.HTTP {
			values = append(values, urlSecrets(cfg.HTTP[i].URL)...)
		}
	}

	return values
}

// secretParts returns the parts of a secret value of the given kind that are
// secrets on their own: the part of a bot token after the colon (the part
// before is the public bot id), the password inside a DSN.
func secretParts(kind, v string) []string {
	switch kind {
	case secretToken:
		if _, after, ok := strings.Cut(v, ":"); ok && after != "" {
			return []string{after}
		}
	case secretDSN:
		return dsnPasswords(v)
	}

	return nil
}

// urlSecrets returns the userinfo password and every query parameter value of
// rawURL, which a body echoing the request URL could leak. The username is not
// a secret and is left out. A URL that does not parse yields none. NewMasker drops values that are too short.
func urlSecrets(rawURL string) []string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil
	}

	var out []string
	if u.User != nil {
		if pw, ok := u.User.Password(); ok {
			out = append(out, pw, rawPassword(rawURL))
		}
	}
	for _, vs := range u.Query() {
		out = append(out, vs...)
	}
	// The percent-encoded forms, as a server echoing the raw request URL
	// would show them.
	for _, pair := range strings.FieldsFunc(u.RawQuery, func(r rune) bool { return r == '&' || r == ';' }) {
		if _, v, ok := strings.Cut(pair, "="); ok {
			out = append(out, v)
		}
	}

	return slices.DeleteFunc(out, func(v string) bool { return v == "" })
}

// rawPassword returns the userinfo password of rawURL as written (percent-
// encoded); empty when there is none.
func rawPassword(rawURL string) string {
	_, rest, ok := strings.Cut(rawURL, "://")
	if !ok {
		return ""
	}

	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}

	at := strings.LastIndex(rest, "@")
	if at < 0 {
		return ""
	}

	_, pw, _ := strings.Cut(rest[:at], ":")

	return pw
}

// dsnPasswords returns the passwords inside a PostgreSQL DSN: in URL form
// the userinfo password (postgres://user:pass@host/db) and a password query
// parameter (?password=pass), in key=value form password=pass. Empty ones
// are left out.
func dsnPasswords(dsn string) []string {
	if !strings.Contains(dsn, "://") {
		if pw := keyValuePassword(dsn); pw != "" {
			return []string{pw}
		}

		return nil
	}

	u, err := url.Parse(dsn)
	if err != nil {
		return nil
	}

	var out []string
	if u.User != nil {
		if pw, _ := u.User.Password(); pw != "" {
			out = append(out, pw)
		}
	}

	for _, pw := range u.Query()["password"] {
		if pw != "" {
			out = append(out, pw)
		}
	}

	return out
}

// keyValuePassword scans a key=value DSN for password.
func keyValuePassword(dsn string) string {
	for rest := strings.TrimSpace(dsn); rest != ""; rest = strings.TrimSpace(rest) {
		key, after, ok := strings.Cut(rest, "=")
		if !ok {
			return ""
		}

		var val string
		val, rest = readDSNValue(strings.TrimLeft(after, " "))
		if strings.TrimSpace(key) == "password" {
			return val
		}
	}

	return ""
}

// readDSNValue reads one value, honouring single quotes and backslash
// escapes, and returns it with the text after it.
func readDSNValue(s string) (value, rest string) {
	var val strings.Builder

	quoted := strings.HasPrefix(s, "'")
	if quoted {
		s = s[1:]
	}

	i := 0
	for ; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			i++
			val.WriteByte(s[i])

			continue
		}
		if (quoted && c == '\'') || (!quoted && c == ' ') {
			break
		}
		val.WriteByte(c)
	}

	return val.String(), s[min(i+1, len(s)):]
}
