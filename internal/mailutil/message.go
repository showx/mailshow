package mailutil

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/transform"
)

const maxStoredBody = 200_000

// Attachment 是一封邮件里可下载的附件。Index 与原文中的出现顺序一致。
type Attachment struct {
	Index       int    `json:"index"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

// Parsed 是投递和网页阅读用的邮件摘要。原文始终单独保存。
type Parsed struct {
	FromAddr    string
	FromName    string
	To          []string
	Cc          []string
	Subject     string
	MessageID   string
	InReplyTo   string
	Text        string
	HTML        string
	Attachments []Attachment
	Truncated   bool
	Date        time.Time
}

// Compose 是网页发信时的内容。Bcc 只进入信封，不写进信头。
type Compose struct {
	FromName   string
	FromAddr   string
	To         []string
	Cc         []string
	Bcc        []string
	Subject    string
	Text       string
	InReplyTo  string
	References string
}

func Parse(raw []byte) Parsed {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		text, truncated := clipBytes(string(raw), maxStoredBody)
		return Parsed{Text: text, Truncated: truncated}
	}
	dec := &mime.WordDecoder{CharsetReader: charsetReader}
	decode := func(s string) string {
		s = strings.TrimSpace(s)
		if s == "" {
			return ""
		}
		out, err := dec.DecodeHeader(s)
		if err != nil {
			return s
		}
		return out
	}
	parsed := Parsed{
		Subject:   oneLine(decode(msg.Header.Get("Subject"))),
		MessageID: oneLine(msg.Header.Get("Message-Id")),
		InReplyTo: oneLine(msg.Header.Get("In-Reply-To")),
	}
	if froms, err := mail.ParseAddressList(msg.Header.Get("From")); err == nil && len(froms) > 0 {
		if email, err := CanonicalEmail(froms[0].Address); err == nil {
			parsed.FromAddr = email
		}
		parsed.FromName = oneLine(froms[0].Name)
	}
	parsed.To = addressList(msg.Header.Get("To"))
	parsed.Cc = addressList(msg.Header.Get("Cc"))
	if t, err := msg.Header.Date(); err == nil {
		parsed.Date = t
	}
	state := &walkState{cid: map[string]string{}}
	consumeEntity(msg.Header, msg.Body, false, state)
	if strings.TrimSpace(state.text) == "" && state.html != "" {
		state.text = HTMLToText(state.html)
	}
	state.applyCID()
	parsed.Text = state.text
	parsed.HTML = SanitizeHTML(state.html)
	parsed.Attachments = state.attachments
	if len(parsed.Text) > maxStoredBody {
		parsed.Text, _ = clipBytes(parsed.Text, maxStoredBody)
		parsed.Truncated = true
	}
	if len(parsed.HTML) > maxStoredBody {
		parsed.HTML = ""
		parsed.Truncated = true
	}
	return parsed
}

func ExtractAttachment(raw []byte, index int) (Attachment, []byte, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return Attachment{}, nil, err
	}
	state := &walkState{cid: map[string]string{}, extract: index, extracting: true}
	consumeEntity(msg.Header, msg.Body, false, state)
	if !state.found {
		return Attachment{}, nil, fmt.Errorf("附件不存在")
	}
	return state.foundMeta, state.foundData, nil
}

type walkState struct {
	text        string
	html        string
	attachments []Attachment
	cid         map[string]string
	extract     int
	extracting  bool
	found       bool
	foundMeta   Attachment
	foundData   []byte
	next        int
}

func consumeEntity(header mail.Header, body io.Reader, decoded bool, state *walkState) {
	mediaType, params, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || mediaType == "" {
		mediaType = "text/plain"
		if params == nil {
			params = map[string]string{}
		}
	}
	if strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
		mr := multipart.NewReader(body, params["boundary"])
		for {
			part, err := mr.NextPart()
			if err != nil {
				return
			}
			consumeEntity(mail.Header(part.Header), part, true, state)
		}
	}
	data, _ := readPart(header, body, decoded)
	charset := params["charset"]
	content := decodeCharset(charset, data)
	disp, dispParams, _ := mime.ParseMediaType(header.Get("Content-Disposition"))
	filename := cleanFilename(decodeMIMEWord(dispParams["filename"]))
	if filename == "" {
		filename = cleanFilename(decodeMIMEWord(params["name"]))
	}
	cid := strings.Trim(header.Get("Content-Id"), "<> \t")
	lowerType := strings.ToLower(mediaType)
	isText := strings.HasPrefix(lowerType, "text/plain") || strings.HasPrefix(lowerType, "text/html")
	if !isText || strings.EqualFold(disp, "attachment") {
		meta := Attachment{
			Index:       state.next,
			Filename:    filename,
			ContentType: fallbackType(lowerType),
			Size:        int64(len(data)),
		}
		if meta.Filename == "" {
			meta.Filename = fallbackName(meta.ContentType, meta.Index)
		}
		if state.extracting && state.next == state.extract {
			state.found = true
			state.foundMeta = meta
			state.foundData = data
		}
		state.attachments = append(state.attachments, meta)
		state.next++
		if strings.HasPrefix(lowerType, "image/") && cid != "" && len(data) > 0 && len(data) <= 500_000 {
			state.cid[cid] = "data:" + fallbackType(lowerType) + ";base64," + base64.StdEncoding.EncodeToString(data)
		}
		return
	}
	if strings.HasPrefix(lowerType, "text/plain") && state.text == "" {
		state.text = content
	}
	if strings.HasPrefix(lowerType, "text/html") && state.html == "" {
		state.html = content
	}
	_ = cid
}

func (state *walkState) applyCID() {
	if state.html == "" || len(state.cid) == 0 {
		return
	}
	for cid, uri := range state.cid {
		state.html = strings.ReplaceAll(state.html, "cid:"+cid, uri)
	}
}

func addressList(h string) []string {
	list, err := mail.ParseAddressList(h)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, addr := range list {
		email, err := CanonicalEmail(addr.Address)
		if err == nil {
			out = append(out, email)
		}
	}
	return out
}

func Build(hostname string, m Compose) ([]byte, error) {
	from, err := CanonicalEmail(m.FromAddr)
	if err != nil {
		return nil, fmt.Errorf("发件人无效")
	}
	to, err := uniqueEmails(m.To)
	if err != nil {
		return nil, err
	}
	cc, err := uniqueEmails(m.Cc)
	if err != nil {
		return nil, err
	}
	bcc, err := uniqueEmails(m.Bcc)
	if err != nil {
		return nil, err
	}
	if len(to)+len(cc)+len(bcc) == 0 {
		return nil, fmt.Errorf("至少填写一个收件人")
	}
	if strings.TrimSpace(hostname) == "" {
		hostname = "localhost"
	}
	subject := oneLine(m.Subject)
	text := strings.ReplaceAll(m.Text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	htmlBody := "<div style=\"white-space:pre-wrap;font-family:sans-serif\">" + html.EscapeString(text) + "</div>"
	boundary := "mailshow_" + randomHex(12)
	messageID := fmt.Sprintf("<%d.%s@%s>", time.Now().UnixNano(), randomHex(6), hostname)

	var b strings.Builder
	fmt.Fprintf(&b, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	fmt.Fprintf(&b, "From: %s\r\n", formatAddress(oneLine(m.FromName), from))
	if len(to) > 0 {
		fmt.Fprintf(&b, "To: %s\r\n", strings.Join(to, ", "))
	}
	if len(cc) > 0 {
		fmt.Fprintf(&b, "Cc: %s\r\n", strings.Join(cc, ", "))
	}
	fmt.Fprintf(&b, "Subject: %s\r\n", encodeWord(subject))
	fmt.Fprintf(&b, "Message-ID: %s\r\n", messageID)
	if reply := oneLine(m.InReplyTo); reply != "" {
		fmt.Fprintf(&b, "In-Reply-To: %s\r\n", reply)
		refs := oneLine(m.References)
		if refs == "" {
			refs = reply
		}
		fmt.Fprintf(&b, "References: %s\r\n", refs)
	}
	fmt.Fprintf(&b, "MIME-Version: 1.0\r\n")
	fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n", boundary)
	b.WriteString("\r\n")
	writePart(&b, boundary, "text/plain", text)
	writePart(&b, boundary, "text/html", htmlBody)
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return []byte(b.String()), nil
}

// Recipients 返回信封收件人，包含密送。
func Recipients(to, cc, bcc []string) ([]string, error) {
	all := append(append(append([]string{}, to...), cc...), bcc...)
	return uniqueEmails(all)
}

func uniqueEmails(list []string) ([]string, error) {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(list))
	for _, item := range list {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		email, err := CanonicalEmail(item)
		if err != nil {
			return nil, fmt.Errorf("地址无效: %s", strings.TrimSpace(item))
		}
		if _, ok := seen[email]; ok {
			continue
		}
		seen[email] = struct{}{}
		out = append(out, email)
	}
	return out, nil
}

func Join(list []string) string {
	return strings.Join(list, ", ")
}

func Snippet(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	r := []rune(text)
	if len(r) > 140 {
		return string(r[:140]) + "…"
	}
	return text
}

func HTMLToText(s string) string {
	var b strings.Builder
	tokenizer := htmlTokenizer(s)
	skip := 0
	for {
		tt := tokenizer.Next()
		if tt == htmlError {
			break
		}
		token := tokenizer.Token()
		switch tt {
		case htmlStartTag:
			if token.Data == "script" || token.Data == "style" {
				skip++
			}
			if token.Data == "br" || token.Data == "p" || token.Data == "div" || token.Data == "tr" || token.Data == "li" {
				b.WriteByte('\n')
			}
		case htmlEndTag:
			if (token.Data == "script" || token.Data == "style") && skip > 0 {
				skip--
			}
		case htmlText:
			if skip == 0 {
				b.WriteString(token.Data)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func encodeWord(s string) string {
	if s == "" {
		return ""
	}
	for _, r := range s {
		if r < 32 || r > 126 {
			return mime.BEncoding.Encode("UTF-8", s)
		}
	}
	return s
}

func formatAddress(name, addr string) string {
	if name == "" {
		return addr
	}
	return (&mail.Address{Name: name, Address: addr}).String()
}

func writePart(b *strings.Builder, boundary, contentType, body string) {
	fmt.Fprintf(b, "--%s\r\n", boundary)
	fmt.Fprintf(b, "Content-Type: %s; charset=UTF-8\r\n", contentType)
	b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	b.WriteString(wrap76(base64.StdEncoding.EncodeToString([]byte(body))))
	b.WriteString("\r\n")
}

func wrap76(s string) string {
	var b strings.Builder
	for len(s) > 76 {
		b.WriteString(s[:76])
		b.WriteString("\r\n")
		s = s[76:]
	}
	b.WriteString(s)
	return b.String()
}

func readPart(header mail.Header, body io.Reader, fromMultipart bool) ([]byte, error) {
	cte := strings.ToLower(strings.TrimSpace(header.Get("Content-Transfer-Encoding")))
	// mime/multipart 只会自动解开 quoted-printable，base64 仍要自己解。
	if cte == "base64" {
		return readTransfer("base64", body)
	}
	if cte == "quoted-printable" && !fromMultipart {
		return readTransfer("quoted-printable", body)
	}
	return io.ReadAll(io.LimitReader(body, 32<<20))
}

func readTransfer(cte string, r io.Reader) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "base64":
		decoded := base64.NewDecoder(base64.StdEncoding, stripSpace{r: r})
		return io.ReadAll(io.LimitReader(decoded, 32<<20))
	case "quoted-printable":
		return io.ReadAll(io.LimitReader(quotedprintable.NewReader(r), 32<<20))
	default:
		return io.ReadAll(io.LimitReader(r, 32<<20))
	}
}

type stripSpace struct{ r io.Reader }

func (s stripSpace) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n == 0 {
		return n, err
	}
	w := 0
	for i := 0; i < n; i++ {
		switch p[i] {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			p[w] = p[i]
			w++
		}
	}
	return w, err
}

func decodeCharset(charset string, b []byte) string {
	charset = strings.TrimSpace(charset)
	if charset == "" || strings.EqualFold(charset, "utf-8") || strings.EqualFold(charset, "us-ascii") {
		return string(b)
	}
	reader, err := charsetReader(charset, bytes.NewReader(b))
	if err != nil {
		return string(b)
	}
	out, err := io.ReadAll(reader)
	if err != nil {
		return string(b)
	}
	return string(out)
}

func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	enc, err := htmlindex.Get(charset)
	if err != nil {
		return nil, err
	}
	return transform.NewReader(input, enc.NewDecoder()), nil
}

func decodeMIMEWord(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	dec := &mime.WordDecoder{CharsetReader: charsetReader}
	out, err := dec.DecodeHeader(s)
	if err != nil {
		return s
	}
	return out
}

func cleanFilename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	name = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune("<>:\"|?*", r) {
			return '_'
		}
		return r
	}, name)
	if name == "." || name == ".." {
		return ""
	}
	return name
}

func fallbackType(mediaType string) string {
	if mediaType == "" {
		return "application/octet-stream"
	}
	return mediaType
}

func fallbackName(contentType string, index int) string {
	switch {
	case strings.Contains(contentType, "png"):
		return fmt.Sprintf("image-%d.png", index+1)
	case strings.Contains(contentType, "jpeg"):
		return fmt.Sprintf("image-%d.jpg", index+1)
	case strings.Contains(contentType, "gif"):
		return fmt.Sprintf("image-%d.gif", index+1)
	case strings.Contains(contentType, "pdf"):
		return fmt.Sprintf("file-%d.pdf", index+1)
	default:
		return fmt.Sprintf("attachment-%d", index+1)
	}
}

func clipBytes(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	b := []byte(s[:n])
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return string(b), true
}

func randomHex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// EnsureCRLF 保证原文以 CRLF 结束，方便 SMTP DATA。
func EnsureCRLF(raw []byte) []byte {
	if bytes.HasSuffix(raw, []byte("\r\n")) {
		return raw
	}
	out := make([]byte, 0, len(raw)+2)
	out = append(out, raw...)
	return append(out, '\r', '\n')
}
