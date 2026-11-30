package mailutil

import "golang.org/x/net/html"

// 这些常量让 HTMLToText 不必把 html 包的 token 类型散落到解析代码里。
const (
	htmlError    = html.ErrorToken
	htmlText     = html.TextToken
	htmlStartTag = html.StartTagToken
	htmlEndTag   = html.EndTagToken
)

type htmlTokenStream struct {
	z *html.Tokenizer
}

func htmlTokenizer(s string) *htmlTokenStream {
	return &htmlTokenStream{z: html.NewTokenizer(stringsNewReader(s))}
}

func (t *htmlTokenStream) Next() html.TokenType {
	return t.z.Next()
}

func (t *htmlTokenStream) Token() html.Token {
	return t.z.Token()
}
