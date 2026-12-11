package lux

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dux/lux-go/lux/text"
)

// Message is one HTML mail; c.Mail stores it as the opts of a lux_mail job.
type Message struct {
	To      string   `json:"to"` // "Ana <ana@example.com>" or a bare address
	Subject string   `json:"subject"`
	HTML    string   `json:"html"`
	Inline  []Inline `json:"inline,omitempty"` // files the HTML shows as src="cid:<CID>"
}

// Inline is a file carried in the mail for its HTML to show, so it needs no fetch: a reader
// that blocks remote images still shows it.
type Inline struct {
	CID  string `json:"cid"`  // "logo" for src="cid:logo"
	Type string `json:"type"` // "image/png"
	Data []byte `json:"data"`
}

// mailTimeout bounds one SMTP conversation.
const mailTimeout = time.Minute

// mailJob is lux's job that sends the mail c.Mail queues.
const mailJob = jobPrefix + "mail"

// registerMailJob registers lux_mail in the queue mail (jobs.queues), so mail goes out a few at
// a time, and a failed send is retried and shows in the job viewer. A message that can't be
// built (a bad address) fails without a retry.
func (a *App) registerMailJob() {
	registerJob(a, mailJob, JobOpts{Queue: "mail", Timeout: 2 * mailTimeout}, func(c *Ctx, msg Message) (string, error) {
		m, err := c.App.buildMail(msg)
		if err != nil {
			return "", JobError(err.Error())
		}
		if err := c.App.deliverMail(c.Context(), m); err != nil {
			return "", err
		}
		return "sent to " + m.to + ": " + msg.Subject, nil
	})
}

// Mail queues msg for the job lux_mail and returns once it is checked (a bad address is
// returned). It writes through c.DB(), so inside lux.Tx the mail goes out only when the
// transaction commits; a failed send is retried like any job.
func (c *Ctx) Mail(msg Message) error {
	if _, err := mailTo(msg); err != nil {
		return err
	}
	return c.AddJob(mailJob, msg)
}

// mailTo is the parsed recipient of msg.
func mailTo(msg Message) (*mail.Address, error) {
	to, err := mail.ParseAddress(msg.To)
	if err != nil {
		return nil, fmt.Errorf("lux: mail to %q: %w", msg.To, err)
	}
	return to, nil
}

// SendMail sends msg and waits for the result: over SMTP (STARTTLS when offered, PLAIN auth
// when mail.smtp.user is set), with no mail.smtp.host into ./tmp/mail/<time>-<subject>.html,
// and in the test env into SentMail.
func (a *App) SendMail(ctx context.Context, msg Message) error {
	m, err := a.buildMail(msg)
	if err != nil {
		return err
	}
	return a.deliverMail(ctx, m)
}

// mailHTMLHead heads the HTML body: the whole message, or its part of a multipart one.
const mailHTMLHead = "Content-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n"

// mailToken is a random Message-ID local part or multipart boundary.
func mailToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// builtMail is a message ready to deliver: envelope addresses and the RFC 5322 text.
type builtMail struct {
	msg      Message
	from, to string
	data     []byte
}

func (a *App) buildMail(msg Message) (*builtMail, error) {
	to, err := mailTo(msg)
	if err != nil {
		return nil, err
	}
	m := &builtMail{msg: msg, to: to.Address}
	var head strings.Builder
	if raw := a.Config.Mail.From; raw != "" {
		from, err := mail.ParseAddress(raw)
		if err != nil {
			return nil, fmt.Errorf("lux: mail.from %q: %w", raw, err)
		}
		m.from = from.Address
		head.WriteString("From: " + from.String() + "\r\n")
	}
	_, domain, _ := strings.Cut(m.from, "@")
	if domain == "" {
		domain = "localhost"
	}
	head.WriteString("To: " + to.String() + "\r\n")
	head.WriteString("Subject: " + mime.QEncoding.Encode("utf-8", msg.Subject) + "\r\n")
	head.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	head.WriteString("Message-ID: <" + mailToken() + "@" + domain + ">\r\nMIME-Version: 1.0\r\n")
	var body bytes.Buffer
	body.WriteString(head.String())
	// with files the HTML is the root part of a multipart/related, each file a part after it
	boundary := ""
	if len(msg.Inline) > 0 {
		boundary = mailToken()
		body.WriteString("Content-Type: multipart/related; type=\"text/html\"; boundary=\"" + boundary + "\"\r\n\r\n--" + boundary + "\r\n")
	}
	body.WriteString(mailHTMLHead)
	qp := quotedprintable.NewWriter(&body)
	_, _ = qp.Write([]byte(msg.HTML))
	if err := qp.Close(); err != nil {
		return nil, err
	}
	for _, in := range msg.Inline {
		body.WriteString("\r\n--" + boundary + "\r\nContent-Type: " + in.Type + "\r\nContent-Transfer-Encoding: base64\r\nContent-ID: <" + in.CID + ">\r\nContent-Disposition: inline\r\n\r\n")
		// MIME caps an encoded line at 76 characters
		enc := base64.StdEncoding.EncodeToString(in.Data)
		for ; len(enc) > 76; enc = enc[76:] {
			body.WriteString(enc[:76] + "\r\n")
		}
		body.WriteString(enc)
	}
	if boundary != "" {
		body.WriteString("\r\n--" + boundary + "--\r\n")
	}
	m.data = body.Bytes()
	return m, nil
}

func (a *App) deliverMail(ctx context.Context, m *builtMail) error {
	switch {
	case a.Config.Env == "test":
		a.sentMail.add(m.msg)
		return nil
	case a.Config.Mail.SMTP.Host == "":
		return a.writeMail(m)
	}
	return a.smtpMail(ctx, m)
}

// sentMail holds the test env's mail (SentMail).
type sentMail struct {
	mu   sync.Mutex
	list []Message
}

func (s *sentMail) add(msg Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, msg)
}

// SentMail is the mail sent in the test env, oldest first: there it goes nowhere else. Mail
// queued with c.Mail is sent by its job, so run WorkJobs first.
func (a *App) SentMail() []Message {
	a.sentMail.mu.Lock()
	defer a.sentMail.mu.Unlock()
	return append([]Message(nil), a.sentMail.list...)
}

// ClearMail empties SentMail.
func (a *App) ClearMail() {
	a.sentMail.mu.Lock()
	defer a.sentMail.mu.Unlock()
	a.sentMail.list = nil
}

// writeMail is development delivery: the HTML with the envelope in a comment on top, its
// cid: files as data: URLs so a browser shows them.
func (a *App) writeMail(m *builtMail) error {
	dir := filepath.Join("tmp", "mail")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name := time.Now().Format("20060102-150405.000000") + "-" + mailSlug(m.msg.Subject) + ".html"
	html := m.msg.HTML
	for _, in := range m.msg.Inline {
		html = strings.ReplaceAll(html, "cid:"+in.CID, "data:"+in.Type+";base64,"+base64.StdEncoding.EncodeToString(in.Data))
	}
	head := fmt.Sprintf("<!--\nFrom: %s\nTo: %s\nSubject: %s\n-->\n", a.Config.Mail.From, m.msg.To, m.msg.Subject)
	path := filepath.Join(dir, name)
	// write then rename, so a reader watching the dir never sees half a mail
	if err := os.WriteFile(path+".tmp", []byte(head+html), 0o644); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	slog.Info("lux: mail written", "to", m.msg.To, "path", path)
	return nil
}

// mailSlug is the subject's text.Slug cut to 50 bytes, "mail" when it has none.
func mailSlug(subject string) string {
	if s := strings.TrimRight(text.Cut(text.Slug(subject), 50), "-"); s != "" {
		return s
	}
	return "mail"
}

func (a *App) smtpMail(ctx context.Context, m *builtMail) error {
	cfg := a.Config.Mail.SMTP
	ctx, cancel := context.WithTimeout(ctx, mailTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)))
	if err != nil {
		return err
	}
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	c, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if err := c.Hello(a.baseHost()); err != nil {
		return err
	}
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: cfg.Host}); err != nil {
			return err
		}
	}
	if cfg.User != "" {
		// PlainAuth refuses to send the password unencrypted, except to localhost
		if err := c.Auth(smtp.PlainAuth("", cfg.User, cfg.Password, cfg.Host)); err != nil {
			return err
		}
	}
	if err := c.Mail(m.from); err != nil {
		return err
	}
	if err := c.Rcpt(m.to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(m.data); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}
