package smtpd

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"time"

	"mailshow/internal/deliver"
	"mailshow/internal/mailutil"
	"mailshow/internal/store"
)

type Server struct {
	Addr              string
	Hostname          string
	RequireAuth       bool
	AllowInsecureAuth bool
	MaxBytes          int64
	TLSConfig         *tls.Config
	Store             *store.Store
	Deliver           *deliver.Service
	ln                net.Listener
}

func (s *Server) Listen() error {
	ln, err := net.Listen("tcp", s.Addr)
	if err != nil {
		return err
	}
	s.ln = ln
	return nil
}

func (s *Server) AddrString() string {
	if s.ln == nil {
		return s.Addr
	}
	return s.ln.Addr().String()
}

func (s *Server) Serve() error {
	sem := make(chan struct{}, 100)
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return err
		}
		select {
		case sem <- struct{}{}:
			go func() {
				defer func() { <-sem }()
				s.handle(conn)
			}()
		default:
			_ = conn.Close()
		}
	}
}

func (s *Server) Close() error {
	if s.ln == nil {
		return nil
	}
	return s.ln.Close()
}

type session struct {
	tls          bool
	helo         string
	user         *store.Mailbox
	mailFromSeen bool
	mailFrom     string
	rcpts        []string
	bad          int
}

func (s *Server) handle(conn net.Conn) {
	defer conn.Close()
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetKeepAlive(true)
	}
	remote := conn.RemoteAddr().String()
	reader := bufio.NewReaderSize(conn, 64*1024)
	writer := bufio.NewWriter(conn)
	st := &session{}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))
	writeLine(writer, "220 %s ESMTP Mailshow", s.Hostname)
	for {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))
		line, err := readLine(reader, 8192)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				slog.Debug("smtp 连接结束", "remote", remote, "err", err)
			}
			return
		}
		if line == "" {
			continue
		}
		verb, arg := splitCommand(line)
		switch verb {
		case "EHLO", "HELO":
			st.helo = arg
			st.mailFromSeen = false
			st.mailFrom = ""
			st.rcpts = nil
			s.writeHello(writer, verb, arg, st)
		case "STARTTLS":
			if s.TLSConfig == nil {
				writeLine(writer, "454 TLS not available")
				continue
			}
			if st.tls {
				writeLine(writer, "503 TLS already active")
				continue
			}
			writeLine(writer, "220 Ready to start TLS")
			tlsConn := tls.Server(conn, s.TLSConfig)
			if err := tlsConn.Handshake(); err != nil {
				slog.Info("STARTTLS 失败", "remote", remote, "err", err)
				return
			}
			conn = tlsConn
			reader = bufio.NewReaderSize(conn, 64*1024)
			writer = bufio.NewWriter(conn)
			st = &session{tls: true, helo: st.helo}
		case "AUTH":
			if !s.RequireAuth {
				writeLine(writer, "503 5.5.1 AUTH not available")
				continue
			}
			if !st.tls && !s.AllowInsecureAuth {
				writeLine(writer, "538 5.7.11 encryption required")
				continue
			}
			user, err := s.authenticate(reader, writer, arg)
			if err != nil {
				st.bad++
				writeLine(writer, "535 5.7.8 authentication failed")
				if st.bad >= 5 {
					return
				}
				continue
			}
			st.user = user
			writeLine(writer, "235 2.7.0 authentication succeeded")
		case "MAIL":
			if !strings.HasPrefix(strings.ToUpper(line), "MAIL FROM:") {
				writeLine(writer, "501 5.5.4 syntax error")
				continue
			}
			if s.RequireAuth && st.user == nil {
				writeLine(writer, "530 5.7.0 authentication required")
				continue
			}
			addr, err := extractAddr(line[len("MAIL FROM:"):])
			if err != nil {
				writeLine(writer, "501 5.1.7 bad sender")
				continue
			}
			if addr != "" {
				addr, err = mailutil.CanonicalEmail(addr)
				if err != nil {
					writeLine(writer, "501 5.1.7 bad sender")
					continue
				}
			}
			if s.RequireAuth {
				if err := s.Deliver.CheckMailFrom(st.user, addr); err != nil {
					writeSMTP(writer, err)
					continue
				}
			} else if err := s.Deliver.RejectInboundSender(addr); err != nil {
				writeSMTP(writer, err)
				continue
			}
			st.mailFromSeen = true
			st.mailFrom = addr
			st.rcpts = nil
			writeLine(writer, "250 2.1.0 ok")
		case "RCPT":
			if !strings.HasPrefix(strings.ToUpper(line), "RCPT TO:") {
				writeLine(writer, "501 5.5.4 syntax error")
				continue
			}
			if !st.mailFromSeen {
				writeLine(writer, "503 5.5.1 send MAIL first")
				continue
			}
			if len(st.rcpts) >= 100 {
				writeLine(writer, "452 4.5.3 too many recipients")
				continue
			}
			addr, err := extractAddr(line[len("RCPT TO:"):])
			if err != nil || addr == "" {
				writeLine(writer, "501 5.1.3 bad recipient")
				continue
			}
			addr, err = mailutil.CanonicalEmail(addr)
			if err != nil {
				writeLine(writer, "501 5.1.3 bad recipient")
				continue
			}
			if err := s.Deliver.CheckRcpt(s.RequireAuth, addr); err != nil {
				writeSMTP(writer, err)
				continue
			}
			st.rcpts = append(st.rcpts, addr)
			writeLine(writer, "250 2.1.5 ok")
		case "DATA":
			if !st.mailFromSeen || len(st.rcpts) == 0 {
				writeLine(writer, "503 5.5.1 need MAIL and RCPT")
				continue
			}
			writeLine(writer, "354 End data with <CR><LF>.<CR><LF>")
			raw, tooBig, err := readData(reader, s.MaxBytes)
			if err != nil {
				slog.Debug("读取 DATA 失败", "remote", remote, "err", err)
				return
			}
			if tooBig {
				writeLine(writer, "552 5.3.4 message too big")
				st.mailFromSeen = false
				st.rcpts = nil
				continue
			}
			err = s.Deliver.Accept(deliver.Input{
				Submission: s.RequireAuth,
				User:       st.user,
				MailFrom:   st.mailFrom,
				Recipients: append([]string{}, st.rcpts...),
				Raw:        raw,
				Remote:     remote,
				Helo:       st.helo,
			})
			st.mailFromSeen = false
			st.mailFrom = ""
			st.rcpts = nil
			if err != nil {
				writeSMTP(writer, err)
				continue
			}
			writeLine(writer, "250 2.0.0 queued")
		case "RSET":
			st.mailFromSeen = false
			st.mailFrom = ""
			st.rcpts = nil
			writeLine(writer, "250 2.0.0 ok")
		case "NOOP":
			writeLine(writer, "250 2.0.0 ok")
		case "VRFY", "EXPN":
			writeLine(writer, "252 2.5.2 will not verify")
		case "QUIT":
			writeLine(writer, "221 2.0.0 bye")
			return
		case "HELP":
			writeLine(writer, "214 2.0.0 Mailshow")
		default:
			st.bad++
			writeLine(writer, "500 5.5.1 command unrecognized")
			if st.bad >= 8 {
				return
			}
		}
	}
}

func (s *Server) writeHello(w *bufio.Writer, verb, name string, st *session) {
	if verb == "HELO" {
		writeLine(w, "250 %s", s.Hostname)
		return
	}
	fmt.Fprintf(w, "250-%s\r\n", s.Hostname)
	fmt.Fprintf(w, "250-SIZE %d\r\n", s.MaxBytes)
	fmt.Fprintf(w, "250-8BITMIME\r\n")
	fmt.Fprintf(w, "250-PIPELINING\r\n")
	if s.TLSConfig != nil && !st.tls {
		fmt.Fprintf(w, "250-STARTTLS\r\n")
	}
	if s.RequireAuth && (st.tls || s.AllowInsecureAuth) {
		fmt.Fprintf(w, "250-AUTH PLAIN LOGIN\r\n")
	}
	fmt.Fprintf(w, "250 HELP\r\n")
	_ = w.Flush()
	_ = name
}

func (s *Server) authenticate(r *bufio.Reader, w *bufio.Writer, arg string) (*store.Mailbox, error) {
	mech, rest := splitCommand(arg)
	var user, pass string
	switch mech {
	case "PLAIN":
		payload := rest
		if payload == "" {
			writeLine(w, "334 ")
			line, err := readLine(r, 8192)
			if err != nil {
				return nil, err
			}
			payload = line
		}
		raw, err := decodeB64(payload)
		if err != nil {
			return nil, err
		}
		parts := bytes.Split(raw, []byte{0})
		if len(parts) < 2 {
			return nil, errors.New("bad plain")
		}
		if len(parts) >= 3 {
			user = string(parts[1])
			pass = string(parts[2])
		} else {
			user = string(parts[0])
			pass = string(parts[1])
		}
	case "LOGIN":
		userB64 := rest
		if userB64 == "" {
			writeLine(w, "334 VXNlcm5hbWU6")
			line, err := readLine(r, 8192)
			if err != nil {
				return nil, err
			}
			userB64 = line
		}
		writeLine(w, "334 UGFzc3dvcmQ6")
		passB64, err := readLine(r, 8192)
		if err != nil {
			return nil, err
		}
		ub, err := decodeB64(userB64)
		if err != nil {
			return nil, err
		}
		pb, err := decodeB64(passB64)
		if err != nil {
			return nil, err
		}
		user, pass = string(ub), string(pb)
	default:
		return nil, errors.New("unsupported")
	}
	return s.Store.Authenticate(strings.TrimSpace(user), pass)
}

func writeSMTP(w *bufio.Writer, err error) {
	var se *deliver.SMTPError
	if errors.As(err, &se) {
		writeLine(w, "%d %s", se.Code, se.Msg)
		return
	}
	slog.Error("smtp 处理失败", "err", err)
	writeLine(w, "451 4.3.0 temporary failure")
}

func writeLine(w *bufio.Writer, format string, args ...any) {
	if !strings.HasSuffix(format, "\r\n") {
		format += "\r\n"
	}
	fmt.Fprintf(w, format, args...)
	_ = w.Flush()
}

func readLine(r *bufio.Reader, max int) (string, error) {
	var buf []byte
	for {
		part, err := r.ReadSlice('\n')
		buf = append(buf, part...)
		if len(buf) > max {
			return "", errors.New("line too long")
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(buf), "\r\n"), nil
	}
}

func readData(r *bufio.Reader, max int64) ([]byte, bool, error) {
	if max <= 0 {
		max = 25 << 20
	}
	var b bytes.Buffer
	tooBig := false
	for {
		line, err := readLine(r, 64*1024)
		if err != nil {
			return nil, false, err
		}
		if line == "." {
			break
		}
		if strings.HasPrefix(line, ".") {
			line = line[1:]
		}
		if int64(b.Len())+int64(len(line))+2 > max {
			tooBig = true
			continue
		}
		b.WriteString(line)
		b.WriteString("\r\n")
	}
	return b.Bytes(), tooBig, nil
}

func splitCommand(line string) (string, string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return "", ""
	}
	parts := strings.SplitN(line, " ", 2)
	verb := strings.ToUpper(parts[0])
	arg := ""
	if len(parts) == 2 {
		arg = strings.TrimSpace(parts[1])
	}
	return verb, arg
}

func extractAddr(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "<>" {
		return "", nil
	}
	if strings.HasPrefix(s, "<") {
		end := strings.IndexByte(s, '>')
		if end < 1 {
			return "", errors.New("bad path")
		}
		return strings.TrimSpace(s[1:end]), nil
	}
	field := strings.Fields(s)
	if len(field) == 0 {
		return "", errors.New("bad path")
	}
	return strings.Trim(field[0], "<>"), nil
}

func decodeB64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}
