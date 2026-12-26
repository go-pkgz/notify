package notify

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	mailer "github.com/go-pkgz/email"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEmailNew(t *testing.T) {
	smtpParams := SMTPParams{
		Host:        "test@host",
		Port:        1000,
		TLS:         true,
		HELOHost:    "helo.example.org",
		Username:    "test@username",
		Password:    "test@password",
		LoginAuth:   true,
		ContentType: "text/html",
		Charset:     "UTF-8",
		TimeOut:     time.Second,
	}

	email := NewEmail(smtpParams)

	assert.NotNil(t, email, "email returned")

	assert.Equal(t, "mailto", email.Schema())
	assert.Equal(t, smtpParams.TimeOut, email.TimeOut, "SMTPParams.TimOut unchanged after creation")
	assert.Equal(t, smtpParams.Host, email.Host, "SMTPParams.Host unchanged after creation")
	assert.Equal(t, smtpParams.Username, email.Username, "SMTPParams.Username unchanged after creation")
	assert.Equal(t, smtpParams.Password, email.Password, "SMTPParams.Password unchanged after creation")
	assert.Equal(t, smtpParams.Port, email.Port, "SMTPParams.Port unchanged after creation")
	assert.Equal(t, smtpParams.TLS, email.TLS, "SMTPParams.TLS unchanged after creation")
	assert.Equal(t, smtpParams.ContentType, email.ContentType, "SMTPParams.ContentType unchanged after creation")
	assert.Equal(t, smtpParams.Charset, email.Charset, "SMTPParams.Charset unchanged after creation")
	assert.Equal(t, smtpParams.LoginAuth, email.LoginAuth, "SMTPParams.LoginAuth unchanged after creation")
	assert.Equal(t, smtpParams.HELOHost, email.HELOHost, "SMTPParams.HELOHost unchanged after creation")
	// sender reports the greeting hostname it will use, so this asserts the option reached it
	assert.Contains(t, email.sender.String(), `helo:"helo.example.org"`)
}

func TestEmailDefaultHELOHost(t *testing.T) {
	email := NewEmail(SMTPParams{Host: "test@host"})
	assert.Contains(t, email.sender.String(), `helo:"localhost"`, "greeting hostname is unchanged without HELOHost set")
}

func TestEmailNew_SenderOptions(t *testing.T) {
	tbl := []struct {
		name   string
		params SMTPParams
		want   []mailer.Option
	}{
		{"nothing set, defaults of the email package", SMTPParams{}, nil},
		{"port", SMTPParams{Port: 587}, []mailer.Option{mailer.Port(587)}},
		{"tls", SMTPParams{TLS: true}, []mailer.Option{mailer.TLS(true)}},
		{"starttls", SMTPParams{StartTLS: true}, []mailer.Option{mailer.STARTTLS(true)}},
		{"skip verify", SMTPParams{InsecureSkipVerify: true}, []mailer.Option{mailer.InsecureSkipVerify(true)}},
		{"helo", SMTPParams{HELOHost: "helo.example.org"}, []mailer.Option{mailer.HELOHost("helo.example.org")}},
		{"content type", SMTPParams{ContentType: "text/html"}, []mailer.Option{mailer.ContentType("text/html")}},
		{"charset", SMTPParams{Charset: "koi8-r"}, []mailer.Option{mailer.Charset("koi8-r")}},
		{"timeout", SMTPParams{TimeOut: time.Second}, []mailer.Option{mailer.TimeOut(time.Second)}},
		{"auth", SMTPParams{Username: "user", Password: "password"}, []mailer.Option{mailer.Auth("user", "password")}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			tt.params.Host = "smtp.example.org"
			assert.Equal(t, mailer.NewSender("smtp.example.org", tt.want...).String(), NewEmail(tt.params).sender.String())
		})
	}
}

func TestEmailNew_Auth(t *testing.T) {
	tbl := []struct {
		name   string
		params SMTPParams
		want   []string // commands after EHLO, credentials in base64
	}{
		{"plain by default", SMTPParams{Username: "user", Password: "password"}, []string{"AUTH PLAIN AHVzZXIAcGFzc3dvcmQ="}},
		{"login", SMTPParams{Username: "user", Password: "password", LoginAuth: true}, []string{"AUTH LOGIN dXNlcg==", "cGFzc3dvcmQ="}},
		{"no user name, no auth", SMTPParams{Password: "password"}, []string{"MAIL FROM:<from@example.org>"}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer ln.Close()
			commands := make(chan string, len(tt.want))
			go func() {
				defer close(commands)
				conn, e := ln.Accept()
				if e != nil {
					return
				}
				defer conn.Close()
				in := bufio.NewScanner(conn)
				_, _ = io.WriteString(conn, "220 ready\r\n")
				in.Scan() // EHLO
				_, _ = io.WriteString(conn, "250-hello\r\n250 AUTH PLAIN LOGIN\r\n")
				for i := range tt.want {
					if i > 0 {
						_, _ = io.WriteString(conn, "334 UGFzc3dvcmQ6\r\n") // asks for the password
					}
					in.Scan()
					commands <- in.Text()
				}
			}()

			host, portStr, err := net.SplitHostPort(ln.Addr().String())
			require.NoError(t, err)
			tt.params.Host = host
			tt.params.Port, err = strconv.Atoi(portStr)
			require.NoError(t, err)
			err = NewEmail(tt.params).Send(context.Background(), "mailto:to@example.org?from=from@example.org", "text")
			require.Error(t, err, "server hangs up after the last command")
			require.NoError(t, ln.Close()) // ends Accept if Send never connected
			var got []string
			for cmd := range commands {
				got = append(got, cmd)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestEmailSendClientError(t *testing.T) {
	email := NewEmail(SMTPParams{Host: "test@host", Username: "user", TLS: true})

	assert.Equal(t, "email: with username 'user' at server test@host:25 with TLS", email.String(), "port 25 is used when unset")
	assert.Contains(t, email.sender.String(), "smtp://test@host:25,", "the sender connects to the port String reports")
	assert.Equal(t, "email: with username '' at server smtp.example.org:2525 with StartTLS",
		NewEmail(SMTPParams{Host: "smtp.example.org", Port: 2525, StartTLS: true}).String())

	// no destination set
	require.EqualError(t, email.Send(context.Background(), "", ""),
		"problem parsing destination: unsupported scheme , should be mailto")

	// wrong scheme
	require.EqualError(t, email.Send(context.Background(), "https://example.org", ""),
		"problem parsing destination: unsupported scheme https, should be mailto")

	// bad destination set
	require.EqualError(t, email.Send(context.Background(), "%", ""),
		`problem parsing destination: parse "%": invalid URL escape "%"`)

	// bad recipient
	require.EqualError(t, email.Send(context.Background(), "mailto:bad", ""),
		`problem parsing destination: problem parsing email recipients: mail: missing '@' or angle-addr`)

	// unable to find host, with advanced destination parsing test
	assert.Contains(t,
		email.Send(
			context.Background(),
			`mailto:addr1@example.org,"John Wayne"<john@example.org>?subject=test-subj&from="Notifier"<notify@example.org>`,
			"test",
		).Error(),
		"no such host",
	)

	// canceled context
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.EqualError(t, email.Send(ctx, "mailto:test@example.org?from=notify@example.org", ""), "context canceled")
}

func TestEmail_SendCancellationAfterConnect(t *testing.T) {
	// server accepts the connection, greets and stops responding
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	var wg sync.WaitGroup
	defer wg.Wait()
	defer func() { _ = ln.Close() }()

	var once sync.Once
	greeted := make(chan struct{}) // closed once the client sent a command, i.e. it is past the connection and the greeting
	wg.Go(func() {
		for {
			conn, e := ln.Accept()
			if e != nil {
				return
			}
			wg.Go(func() {
				defer func() { _ = conn.Close() }()
				// server side gives up on its own, so a regression fails the test instead of hanging the suite
				_ = conn.SetDeadline(time.Now().Add(time.Second * 20))
				_, _ = fmt.Fprint(conn, "220 localhost ESMTP stub\r\n")
				buf := make([]byte, 1)
				if _, e := conn.Read(buf); e == nil {
					once.Do(func() { close(greeted) })
				}
				_, _ = io.Copy(io.Discard, conn)
			})
		}
	})

	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(portStr)
	require.NoError(t, err)

	// connection timeout is long on purpose, the context should terminate the send
	email := NewEmail(SMTPParams{Host: host, Port: port, TimeOut: time.Minute})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// cancel only once the transaction is past the connection, otherwise the test proves nothing
	go func() {
		<-greeted
		cancel()
	}()
	failsafe := time.AfterFunc(time.Second*30, cancel)
	defer failsafe.Stop()

	st := time.Now()
	err = email.Send(ctx, "mailto:test@example.org?from=notify@example.org", "test")
	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled, "cancellation is visible to the caller")
	assert.Less(t, time.Since(st), time.Second*5, "send is terminated by the context, not by the stalled server")
	select {
	case <-greeted:
	default:
		t.Fatal("send was canceled before the connection was established, the test proves nothing")
	}
}

func TestEmail_ParseDestinationRequiresFrom(t *testing.T) {
	e := NewEmail(SMTPParams{Host: "127.0.0.1"})
	for _, destination := range []string{
		"mailto:a@example.org",
		"mailto:a@example.org?subject=s",
		"mailto:a@example.org?from=",
		"mailto:a@example.org?from=%20",
	} {
		t.Run(destination, func(t *testing.T) {
			_, err := e.parseDestination(destination)
			require.EqualError(t, err, `"from" query parameter is required`)
		})
	}
	require.EqualError(t, e.Send(context.Background(), "mailto:a@example.org?subject=s", "text"),
		`problem parsing destination: "from" query parameter is required`, "nothing is sent without a sender")

	params, err := e.parseDestination(`mailto:a@example.org?from="Notifier"<notify@example.org>`)
	require.NoError(t, err)
	assert.Equal(t, `"Notifier"<notify@example.org>`, params.From)
}

func TestEmail_ParseDestinationRepeatedSubject(t *testing.T) {
	e := NewEmail(SMTPParams{Host: "127.0.0.1"})
	params, err := e.parseDestination("mailto:a@example.org?from=n@example.org&subject=first&subject=second")
	require.NoError(t, err)
	assert.Equal(t, "first", params.Subject)
}

func TestEmail_ParseDestinationDecodesRecipients(t *testing.T) {
	e := NewEmail(SMTPParams{Host: "127.0.0.1"})
	for destination, want := range map[string][]string{
		"mailto:a%2Btag@example.org?from=n@example.org":                      {"a+tag@example.org"},
		"mailto:a+tag@example.org?from=n@example.org":                        {"a+tag@example.org"},
		"mailto:a%2Btag@example.org,b@example.org?from=n@example.org":        {"a+tag@example.org", "b@example.org"},
		`mailto:"John Wayne"<j%2Bw@example.org>?from=n@example.org`:          {`"John Wayne" <j+w@example.org>`},
		"mailto:user%host@relay.example.org?from=n@example.org":              {"user%host@relay.example.org"},
		"mailto:%61%62c@example.org?from=n@example.org":                      {"abc@example.org"},
		"mailto:addr1@example.org,addr2@example.org?from=notify@example.org": {"addr1@example.org", "addr2@example.org"},
	} {
		t.Run(destination, func(t *testing.T) {
			params, err := e.parseDestination(destination)
			require.NoError(t, err)
			assert.Equal(t, want, params.To)
		})
	}

	// an encoded separator would turn one recipient into several or into another one
	for _, destination := range []string{
		"mailto:a%2Cb@example.org?from=n@example.org",
		"mailto:a%40evil.example.org%2Cv@example.org?from=n@example.org",
		"mailto:a%3Cv%40evil.example.org%3E@example.org?from=n@example.org",
		"mailto:a%20b@example.org?from=n@example.org",
	} {
		t.Run(destination, func(t *testing.T) {
			_, err := e.parseDestination(destination)
			require.ErrorContains(t, err, "problem parsing email recipients: recipient ")
			require.ErrorContains(t, err, " is not one address once decoded")
		})
	}
}

func TestMailto_Destination(t *testing.T) {
	e := NewEmail(SMTPParams{Host: "127.0.0.1"})
	sent := func(to ...string) Mailto {
		return Mailto{To: to, From: `"Me & Co" <me+notify@example.org>`, Subject: "50% off? #1 & more+",
			UnsubscribeLink: "https://example.org/unsubscribe?site=a&tkn=b+c"}
	}

	for name, tt := range map[string]struct{ to, want []string }{
		"plain":                 {[]string{"a@example.org"}, []string{"a@example.org"}},
		"several":               {[]string{"a@example.org", "B <b@example.org>"}, []string{"a@example.org", `"B" <b@example.org>`}},
		"plus":                  {[]string{"a+tag@example.org"}, []string{"a+tag@example.org"}},
		"percent":               {[]string{"a%2Btag@example.org"}, []string{"a%2Btag@example.org"}},
		"question mark":         {[]string{"a?from=x@example.org"}, []string{"a?from=x@example.org"}},
		"number sign":           {[]string{"a#b@example.org"}, []string{"a#b@example.org"}},
		"leading slash":         {[]string{"/a@example.org"}, []string{"/a@example.org"}},
		"address literal":       {[]string{"a@[192.0.2.1]"}, []string{"a@[192.0.2.1]"}},
		"non-ASCII address":     {[]string{"читатель@example.org"}, []string{"читатель@example.org"}},
		"spaces around":         {[]string{" a@example.org "}, []string{"a@example.org"}},
		"name with quotes":      {[]string{`"A \"B\", C\\D" <a@example.org>`}, []string{`"A \"B\", C\\D" <a@example.org>`}},
		"name with percent":     {[]string{"100%25 <a%b@example.org>"}, []string{`"100%25" <a%b@example.org>`}},
		"non-ASCII name":        {[]string{"Имя <a@example.org>"}, []string{"=?utf-8?q?=D0=98=D0=BC=D1=8F?= <a@example.org>"}},
		"non-ASCII name, coded": {[]string{"=?utf-8?q?=D0=98=D0=BC=D1=8F?= <a@example.org>"}, []string{"=?utf-8?q?=D0=98=D0=BC=D1=8F?= <a@example.org>"}},
	} {
		t.Run(name, func(t *testing.T) {
			m := sent(tt.to...)
			destination, err := m.Destination()
			require.NoError(t, err)
			params, err := e.parseDestination(destination)
			require.NoError(t, err, destination)
			assert.Equal(t, tt.want, params.To, destination)
			assert.Equal(t, m.From, params.From)
			assert.Equal(t, m.Subject, params.Subject)
			assert.Equal(t, m.UnsubscribeLink, params.UnsubscribeLink)
		})
	}

	for _, to := range []string{
		"", "a", "a@example.org,b@example.org", "a@example.org, B <b@example.org>",
		`"a b"@example.org`, `"a,b"@example.org`, `"\"a\""@example.org`,
		"Who? <a@example.org>", "No #1 <a@example.org>", "=?utf-8?q?a=0D=0Ab?= <a@example.org>",
		"=?utf-8?q?=FF?= <a@example.org>", `"Отдел\\Имя" <a@example.org>`,
	} {
		t.Run("refused "+to, func(t *testing.T) {
			_, err := sent("ok@example.org", to).Destination()
			require.ErrorContains(t, err, fmt.Sprintf("recipient %q", to))
		})
	}

	_, err := Mailto{From: "me@example.org"}.Destination()
	require.EqualError(t, err, "no recipients")
	_, err = Mailto{To: []string{"a@example.org"}, From: " "}.Destination()
	require.EqualError(t, err, "no sender")

	destination, err := Mailto{To: []string{"a+b@example.org"}, From: "me+b@example.org", Subject: "a b"}.Destination()
	require.NoError(t, err)
	assert.Equal(t, "mailto:a+b@example.org?from=me%2Bb%40example.org&subject=a+b", destination)
}
