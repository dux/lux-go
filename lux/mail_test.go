package lux

import (
	"context"
	"encoding/base64"
	"io"
	"mime"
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

	// background send, then an inline one while every sender slot is taken
	if err := app.Mail(ctx, Message{To: "ana@example.com", Subject: "Async", HTML: "a"}); err != nil {
		t.Fatal(err)
	}
	app.mailWG.Wait()
	for range mailSenders {
		app.mailSlots <- struct{}{}
	}
	if err := app.Mail(ctx, Message{To: "ana@example.com", Subject: "", HTML: "b"}); err != nil {
		t.Fatal(err)
	}
	for range mailSenders {
		<-app.mailSlots
	}
	var names []string
	for name := range mailFiles(t) {
		names = append(names, name[strings.LastIndexByte(name, '-')+1:])
	}
	if got := strings.Join(names, ","); !strings.Contains(got, "async.html") || !strings.Contains(got, "mail.html") || len(names) != 3 {
		t.Errorf("files after Mail = %v", names)
	}

	if err := app.Mail(ctx, Message{To: "not an address", Subject: "x"}); err == nil || !strings.Contains(err.Error(), `lux: mail to "not an address"`) {
		t.Errorf("bad address = %v", err)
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
				m.to = line[len("RCPT TO:"):]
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

func TestMailSMTP(t *testing.T) {
	app := newApp(t, nil, nil)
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

func TestMailConfig(t *testing.T) {
	if _, err := loadTest(t, "test", baseYAML+"  mail:\n    smtp:\n      host: smtp.test\n"); err == nil || !strings.Contains(err.Error(), "mail.from is required with mail.smtp.host") {
		t.Errorf("smtp without from = %v", err)
	}
	if _, err := loadTest(t, "test", baseYAML+"  mail:\n    from: nope\n"); err == nil || !strings.Contains(err.Error(), `mail.from "nope"`) {
		t.Errorf("bad from = %v", err)
	}
}
