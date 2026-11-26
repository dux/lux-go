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
	"time"
)

// Message is one HTML mail.
type Message struct {
	To      string // "Ana <ana@example.com>" or a bare address
	Subject string
	HTML    string
	Inline  []Inline // files the HTML shows as src="cid:<CID>"
}

// Inline is a file carried in the mail for its HTML to show, so it needs no fetch: a reader
// that blocks remote images still shows it.
type Inline struct {
	CID  string // "logo" for src="cid:logo"
	Type string // "image/png"
	Data []byte
}

// mailSenders caps the background sends of App.Mail.
const mailSenders = 4

// mailTimeout bounds one SMTP conversation.
const mailTimeout = time.Minute

// Mail sends msg in the background and returns once it is built; when mailSenders sends are
// already running it sends inline instead. Background errors are logged with slog; App.Close
// waits for running sends.
func (a *App) Mail(ctx context.Context, msg Message) error {
	m, err := a.buildMail(msg)
	if err != nil {
		return err
	}
	select {
	case a.mailSlots <- struct{}{}:
	default:
		return a.deliverMail(ctx, m)
	}
	a.mailWG.Add(1)
	go func() {
		defer func() {
			<-a.mailSlots
			a.mailWG.Done()
		}()
		if err := a.deliverMail(context.WithoutCancel(ctx), m); err != nil {
			slog.Error("lux: mail", "to", msg.To, "subject", msg.Subject, "err", err)
		}
	}()
	return nil
}

// SendMail sends msg and waits for the result: over SMTP (STARTTLS when offered, PLAIN auth
// when mail.smtp.user is set), or with no mail.smtp.host into ./tmp/mail/<time>-<subject>.html.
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
	to, err := mail.ParseAddress(msg.To)
	if err != nil {
		return nil, fmt.Errorf("lux: mail to %q: %w", msg.To, err)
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
	if a.Config.Mail.SMTP.Host == "" {
		return a.writeMail(m)
	}
	return a.smtpMail(ctx, m)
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

// mailSlug is the subject lowercased, runs of other characters than a-z and 0-9 as one "-",
// at most 50 bytes.
func mailSlug(subject string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(subject) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
			if b.Len() >= 50 {
				break
			}
		} else {
			dash = true
		}
	}
	if b.Len() == 0 {
		return "mail"
	}
	return b.String()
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
