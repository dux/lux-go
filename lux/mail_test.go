package lux

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mailFiles is the content of every development mail in ./tmp/mail.
func mailFiles(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("tmp", "mail", "*.html"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(path)] = string(data)
	}
	return out
}

func TestMailDevelopmentWritesFiles(t *testing.T) {
	app := newApp(t, nil, nil)
	t.Chdir(t.TempDir())
	app.Config.Env = "development"
	app.Config.Mail.From = "AuthCog <bot@authcog.com>"
	ctx := context.Background()
	msg := Message{To: "Ana <ana@example.com>", Subject: "Your login link!", HTML: "<p>hi</p>"}
	if err := app.SendMail(ctx, msg); err != nil {
		t.Fatal(err)
	}
	files := mailFiles(t)
	if len(files) != 1 {
		t.Fatalf("files = %v", files)
	}
	for name, body := range files {
		if !strings.HasSuffix(name, "-your-login-link.html") {
			t.Errorf("file name = %q", name)
		}
		if want := "<!--\nFrom: AuthCog <bot@authcog.com>\nTo: Ana <ana@example.com>\nSubject: Your login link!\n-->\n<p>hi</p>"; body != want {
			t.Errorf("file = %q, want %q", body, want)
		}
	}

	if err := app.SendMail(ctx, Message{To: "ana@example.com", Subject: "", HTML: "b"}); err != nil {
		t.Fatal(err)
	}
	var names []string
	for name := range mailFiles(t) {
		names = append(names, name[strings.LastIndexByte(name, '-')+1:])
	}
	if got := strings.Join(names, ","); !strings.Contains(got, "mail.html") || len(names) != 2 {
		t.Errorf("files = %v, want a subject-less mail named mail.html", names)
	}
}

// c.Mail queues the mail as a lux_mail job: inside lux.Tx only on commit, sent once the job runs,
// and in the test env into SentMail.
func TestMailQueued(t *testing.T) {
	app := newApp(t, nil, nil)
	ctx := context.Background()
	c := system(app)
	msg := Message{To: "Ana <ana@example.com>", Subject: "Hi", HTML: "<p>hi</p>", Inline: []Inline{{CID: "logo", Type: "image/png", Data: []byte{0x89, 'P'}}}}
	errRollback := errors.New("rollback")
	if err := Tx(c, func(c *Ctx) error {
		if err := c.Mail(msg); err != nil {
			return err
		}
		return errRollback
	}); !errors.Is(err, errRollback) {
		t.Fatal(err)
	}
	if err := Tx(c, func(c *Ctx) error { return c.Mail(msg) }); err != nil {
		t.Fatal(err)
	}
	if len(app.SentMail()) != 0 {
		t.Fatal("c.Mail sent before its job ran")
	}
	if err := app.WorkJobs(ctx); err != nil {
		t.Fatal(err)
	}
	sent := app.SentMail()
	if len(sent) != 1 || sent[0].To != msg.To || sent[0].Subject != "Hi" || !bytes.Equal(sent[0].Inline[0].Data, msg.Inline[0].Data) {
		t.Fatalf("sent = %+v, want the committed mail once", sent)
	}
	if got := jobRecs(t, app, mailJob); len(got) != 0 {
		t.Errorf("the sent mail kept its job row: %+v", got[0])
	}
	app.ClearMail()
	if len(app.SentMail()) != 0 {
		t.Error("ClearMail left mail")
	}
	if err := c.Mail(Message{To: "not an address", Subject: "x"}); err == nil || !strings.Contains(err.Error(), `lux: mail to "not an address"`) {
		t.Errorf("bad address = %v", err)
	}
}

// A send that fails is retried by the job, without losing the mail.
func TestMailRetried(t *testing.T) {
	app := newApp(t, nil, nil)
	app.Config.ExceptionsLog = ""
	app.Config.Env = "development"
	app.Config.Mail.From = "bot@authcog.com"
	app.Config.Mail.SMTP.Host, app.Config.Mail.SMTP.Port = "127.0.0.1", 1 // nothing listens
	ctx := context.Background()
	if err := system(app).Mail(Message{To: "ana@example.com", Subject: "Hi", HTML: "hi"}); err != nil {
		t.Fatal(err)
	}
	if err := app.WorkJobs(ctx); err != nil {
		t.Fatal(err)
	}
	got := jobRecs(t, app, mailJob)
	if len(got) != 1 || got[0].Status != jobFailed || got[0].RetryCount != 1 || !strings.HasPrefix(got[0].Response, "UNHANDLED: ") {
		t.Fatalf("after a failed send: %+v, want a failed row to retry", got)
	}
}

// fakeSMTP is what fakeSMTPServer received in one session.
type fakeSMTP struct {
	auth, from, to, data string
}

// fakeSMTPServer answers one SMTP session on 127.0.0.1, offering PLAIN auth and no STARTTLS.
func fakeSMTPServer(t *testing.T) (int, <-chan fakeSMTP) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got := make(chan fakeSMTP, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		tp := textproto.NewConn(conn)
		var m fakeSMTP
		_ = tp.PrintfLine("220 fake ESMTP")
		for {
			line, err := tp.ReadLine()
			if err != nil {
				return
			}
			switch cmd := strings.ToUpper(line); {
			case strings.HasPrefix(cmd, "EHLO "):
				_ = tp.PrintfLine("250-fake\r\n250 AUTH PLAIN")
			case strings.HasPrefix(cmd, "AUTH PLAIN "):
				b, _ := base64.StdEncoding.DecodeString(line[len("AUTH PLAIN "):])
				m.auth = string(b)
				_ = tp.PrintfLine("235 ok")
			case strings.HasPrefix(cmd, "MAIL FROM:"):
				m.from = line[len("MAIL FROM:"):]
				_ = tp.PrintfLine("250 ok")
			case strings.HasPrefix(cmd, "RCPT TO:"):
				if m.to != "" {
					m.to += " "
				}
				m.to += line[len("RCPT TO:"):] // every recipient, space-separated
				_ = tp.PrintfLine("250 ok")
			case cmd == "DATA":
				_ = tp.PrintfLine("354 go on")
				data, err := tp.ReadDotBytes()
				if err != nil {
					return
				}
				m.data = string(data)
				_ = tp.PrintfLine("250 queued")
			case cmd == "QUIT":
				_ = tp.PrintfLine("221 bye")
				got <- m
				return
			default:
				_ = tp.PrintfLine("502 unknown")
			}
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, got
}

// Several To and Cc addresses all get the mail; attachments make it a multipart/mixed whose
// first part is the HTML (with its inline files) and the rest the files.
func TestMailRecipientsAndAttachments(t *testing.T) {
	app := newApp(t, nil, nil)
	app.Config.Env = "development"
	port, got := fakeSMTPServer(t)
	cfg := &app.Config.Mail
	cfg.From = "Izlazni <bot@izlazni.com>"
	cfg.SMTP.Host, cfg.SMTP.Port, cfg.SMTP.User, cfg.SMTP.Password = "127.0.0.1", port, "user", "pass"
	pdf := bytes.Repeat([]byte("%PDF-1.7 "), 30)
	msg := Message{
		To: "Ana <ana@example.com>, bob@example.com", Cc: "cc@example.com", Subject: "Račun 1-1-1", HTML: `<img src="cid:logo">Račun`,
		Inline:      []Inline{{CID: "logo", Type: "image/png", Data: []byte{0x89, 'P'}}},
		Attachments: []Attachment{{Name: "račun 1-1-1.pdf", Type: "application/pdf", Data: pdf}},
	}
	if err := app.SendMail(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	m := <-got
	if m.to != "<ana@example.com> <bob@example.com> <cc@example.com>" {
		t.Errorf("envelope recipients = %q", m.to)
	}
	parsed, err := mail.ReadMessage(strings.NewReader(m.data))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Header.Get("To") != `"Ana" <ana@example.com>, <bob@example.com>` || parsed.Header.Get("Cc") != "<cc@example.com>" {
		t.Errorf("headers = %v", parsed.Header)
	}
	kind, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	if err != nil || kind != "multipart/mixed" {
		t.Fatalf("content type = %q, %v", kind, err)
	}
	parts := multipart.NewReader(parsed.Body, params["boundary"])
	part, err := parts.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if kind, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type")); kind != "multipart/related" {
		t.Errorf("first part = %q", kind)
	}
	part, err = parts.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, part))
	if err != nil || !bytes.Equal(body, pdf) || part.FileName() != "račun 1-1-1.pdf" || part.Header.Get("Content-Type") != "application/pdf" {
		t.Errorf("attachment = %q %v, %v", part.FileName(), part.Header, err)
	}
	if _, err := parts.NextPart(); err != io.EOF {
		t.Errorf("extra part: %v", err)
	}

	if err := system(app).Mail(Message{To: "ana@example.com", Cc: "not an address", Subject: "x"}); err == nil || !strings.Contains(err.Error(), `lux: mail cc "not an address"`) {
		t.Errorf("bad cc = %v", err)
	}
}

func TestMailSMTP(t *testing.T) {
	app := newApp(t, nil, nil)
	app.Config.Env = "development"
	port, got := fakeSMTPServer(t)
	cfg := &app.Config.Mail
	cfg.From = "AuthCog <bot@authcog.com>"
	cfg.SMTP.Host, cfg.SMTP.Port, cfg.SMTP.User, cfg.SMTP.Password = "127.0.0.1", port, "user", "pass"
	html := "<p>" + strings.Repeat("Dobar dan, ", 20) + "</p>\n.<b>ćao</b>"
	if err := app.SendMail(context.Background(), Message{To: "Ana <ana@example.com>", Subject: "Prijava ✓", HTML: html}); err != nil {
		t.Fatal(err)
	}
	m := <-got
	if m.auth != "\x00user\x00pass" || m.from != "<bot@authcog.com>" || m.to != "<ana@example.com>" {
		t.Errorf("envelope = %q %q %q", m.auth, m.from, m.to)
	}
	msg, err := mail.ReadMessage(strings.NewReader(m.data))
	if err != nil {
		t.Fatal(err)
	}
	subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if subject != "Prijava ✓" || msg.Header.Get("To") != `"Ana" <ana@example.com>` || msg.Header.Get("From") != `"AuthCog" <bot@authcog.com>` {
		t.Errorf("headers = %v (subject %q)", msg.Header, subject)
	}
	if msg.Header.Get("Content-Type") != "text/html; charset=utf-8" || msg.Header.Get("Message-Id") == "" {
		t.Errorf("headers = %v", msg.Header)
	}
	// ReadDotBytes turns the wire's CRLF back into LF; DATA ends the text with a line break
	body, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
	if err != nil || string(body) != html+"\n" {
		t.Errorf("body = %q, %v", body, err)
	}
}

// With Inline files the mail is multipart/related: the HTML first, then each file as the part
// its cid: names. The development file shows them as data: URLs.
func TestMailInline(t *testing.T) {
	app := newApp(t, nil, nil)
	t.Chdir(t.TempDir())
	app.Config.Env = "development"
	app.Config.Mail.From = "AuthCog <bot@authcog.com>"
	png := bytes.Repeat([]byte{0x89, 'P', 0, 0xff}, 50)
	html := `<img src="cid:logo">ćao`
	msg := Message{To: "ana@example.com", Subject: "Logo", HTML: html, Inline: []Inline{{CID: "logo", Type: "image/png", Data: png}}}
	m, err := app.buildMail(msg)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(m.data))
	if err != nil {
		t.Fatal(err)
	}
	kind, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	if err != nil || kind != "multipart/related" || params["type"] != "text/html" {
		t.Fatalf("content type = %q %v, %v", kind, params, err)
	}
	parts := multipart.NewReader(parsed.Body, params["boundary"])

	// the reader decodes quoted-printable itself
	part, err := parts.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(part)
	if err != nil || string(body) != html || part.Header.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Errorf("html part = %q %v, %v", body, part.Header, err)
	}

	part, err = parts.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	body, err = io.ReadAll(part)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(body), "\r\n") {
		if len(line) > 76 {
			t.Errorf("base64 line of %d characters", len(line))
		}
	}
	data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(string(body), "\r\n", ""))
	if err != nil || !bytes.Equal(data, png) {
		t.Errorf("file part = %q, %v", body, err)
	}
	if h := part.Header; h.Get("Content-ID") != "<logo>" || h.Get("Content-Type") != "image/png" || h.Get("Content-Transfer-Encoding") != "base64" {
		t.Errorf("file part headers = %v", h)
	}
	if _, err := parts.NextPart(); err != io.EOF {
		t.Errorf("after the last part = %v", err)
	}

	if err := app.SendMail(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	for _, file := range mailFiles(t) {
		if want := `<img src="data:image/png;base64,` + base64.StdEncoding.EncodeToString(png) + `">ćao`; !strings.HasSuffix(file, want) {
			t.Errorf("file = %q, want the suffix %q", file, want)
		}
	}
}

func TestMailConfig(t *testing.T) {
	if _, err := loadTest(t, "test", baseYAML+"  mail:\n    smtp:\n      host: smtp.test\n"); err == nil || !strings.Contains(err.Error(), "mail.from is required with mail.smtp.host") {
		t.Errorf("smtp without from = %v", err)
	}
	if _, err := loadTest(t, "test", baseYAML+"  mail:\n    from: nope\n"); err == nil || !strings.Contains(err.Error(), `mail.from "nope"`) {
		t.Errorf("bad from = %v", err)
	}
}
