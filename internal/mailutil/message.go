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
	References  string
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
	Files      []File
}

// File 是发信时附上的文件。
type File struct {
	Filename    string
	ContentType string
	Data        []byte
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
		Subject:    oneLine(decode(msg.Header.Get("Subject"))),
		MessageID:  oneLine(msg.Header.Get("Message-Id")),
		InReplyTo:  oneLine(msg.Header.Get("In-Reply-To")),
		References: oneLine(msg.Header.Get("References")),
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
		b.WriteString("References:")
		lineLen := len("References:")
		for _, id := range strings.Fields(refs) {
			if lineLen+1+len(id) > 78 {
				b.WriteString("\r\n")
				lineLen = 0
			}
			b.WriteByte(' ')
			b.WriteString(id)
			lineLen += 1 + len(id)
		}
		b.WriteString("\r\n")
	}
	fmt.Fprintf(&b, "MIME-Version: 1.0\r\n")
	files := cleanFiles(m.Files)
	if len(files) == 0 {
		fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n", boundary)
		b.WriteString("\r\n")
		writePart(&b, boundary, "text/plain", text)
		writePart(&b, boundary, "text/html", htmlBody)
		fmt.Fprintf(&b, "--%s--\r\n", boundary)
		return []byte(b.String()), nil
	}
	mixed := "mailshow_mix_" + randomHex(12)
	fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=\"%s\"\r\n", mixed)
	b.WriteString("\r\n")
	fmt.Fprintf(&b, "--%s\r\n", mixed)
	fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", boundary)
	writePart(&b, boundary, "text/plain", text)
	writePart(&b, boundary, "text/html", htmlBody)
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	for _, file := range files {
		fmt.Fprintf(&b, "--%s\r\n", mixed)
		fmt.Fprintf(&b, "Content-Type: %s\r\n", file.ContentType)
		fmt.Fprintf(&b, "Content-Disposition: attachment; filename=\"%s\"\r\n", headerFilename(file.Filename))
		b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
		b.WriteString(wrap76(base64.StdEncoding.EncodeToString(file.Data)))
		b.WriteString("\r\n")
	}
	fmt.Fprintf(&b, "--%s--\r\n", mixed)
	return []byte(b.String()), nil
}

// BuildBounce 生成一封交给本站发件人的退信。
func BuildBounce(hostname, to, failedRcpt, reason, originalSubject string) ([]byte, error) {
	to, err := CanonicalEmail(to)
	if err != nil {
		return nil, fmt.Errorf("退信收件人无效")
	}
	if strings.TrimSpace(hostname) == "" {
		hostname = "localhost"
	}
	reason = oneLine(reason)
	if reason == "" {
		reason = "对方服务器拒绝接收"
	}
	failedRcpt = oneLine(failedRcpt)
	originalSubject = oneLine(originalSubject)
	body := "这封邮件没能送到收件人，已经停止重试。\n\n收件人：" + failedRcpt + "\n原因：" + reason + "\n"
	if originalSubject != "" {
		body += "原主题：" + originalSubject + "\n"
	}
	body += "\n这是系统自动退信，请不要回复。"
	var b strings.Builder
	fmt.Fprintf(&b, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	fmt.Fprintf(&b, "From: Mailer-Daemon@%s\r\n", hostname)
	fmt.Fprintf(&b, "To: %s\r\n", to)
	fmt.Fprintf(&b, "Subject: %s\r\n", encodeWord("退信："+failedRcpt))
	fmt.Fprintf(&b, "Message-ID: <%d.%s@%s>\r\n", time.Now().UnixNano(), randomHex(6), hostname)
	b.WriteString("Auto-Submitted: auto-replied\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	b.WriteString(wrap76(base64.StdEncoding.EncodeToString([]byte(body))))
	b.WriteString("\r\n")
	return []byte(b.String()), nil
}

func cleanFiles(files []File) []File {
	out := make([]File, 0, len(files))
	for _, file := range files {
		if len(file.Data) == 0 {
			continue
		}
		name := cleanFilename(file.Filename)
		if name == "" {
			name = "attachment"
		}
		ctype := strings.TrimSpace(file.ContentType)
		if i := strings.IndexAny(ctype, ";\r\n"); i >= 0 {
			ctype = strings.TrimSpace(ctype[:i])
		}
		if ctype == "" || strings.Contains(ctype, " ") {
			ctype = "application/octet-stream"
		}
		file.Filename = name
		file.ContentType = ctype
		out = append(out, file)
	}
	return out
}

func headerFilename(name string) string {
	name = strings.ReplaceAll(name, "\"", "")
	name = strings.ReplaceAll(name, "\\", "")
	for _, r := range name {
		if r < 32 || r > 126 {
			return encodeWord(name)
		}
	}
	return name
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
