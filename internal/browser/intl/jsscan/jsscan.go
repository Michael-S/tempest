// Package jsscan is a small JavaScript lexer shared by the i18n extraction and
// the hardcoded-string gate. It does not parse JavaScript; it only separates
// comments, template literals, regular-expression literals and quoted string
// literals so those gates do not match text inside them.
package jsscan

import "strings"

// Literal is a single- or double-quoted JavaScript string literal.
type Literal struct {
	Value string
	Line  int
}

type tokenKind int

const (
	tokenOther tokenKind = iota
	tokenIdent
	tokenString
	tokenPunct
)

type token struct {
	kind tokenKind
	text string
	line int
}

// Literals returns every single- or double-quoted string literal in src,
// ignoring comments, template literals and regular-expression literals.
func Literals(src string) []Literal {
	tokens := lex(src)
	var out []Literal
	for _, tok := range tokens {
		if tok.kind == tokenString {
			out = append(out, Literal{Value: tok.text, Line: tok.line})
		}
	}
	return out
}

// tKeyHelperNames are the shell helpers whose first string-containing argument
// is a translation key (M12-22). t is the translator itself; the others are
// thin local wrappers that take either the translator or an error before the
// key.
var tKeyHelperNames = map[string]bool{
	"t":            true,
	"l10nText":     true,
	"localText":    true,
	"currentT":     true,
	"translate":    true,
	"errorMessage": true,
}

// TKeys returns the literal translation keys passed to the translator or a
// wrapper around it: bare t("key"), method calls such as ctx.t("key") and
// l10n.t("key"), helper calls like l10nText("key") and
// errorMessage(err, "key"), and ternaries in the key argument
// (t(cond ? "a" : "b")). For each call the first argument containing a key
// literal is used; string literals inside nested expressions of that argument
// or in a ternary condition are ignored.
func TKeys(src string) []string {
	tokens := lex(src)
	var out []string
	for i := 0; i+1 < len(tokens); i++ {
		if tokens[i].kind != tokenIdent || !tKeyHelperNames[tokens[i].text] {
			continue
		}
		if tokens[i+1].kind != tokenPunct || tokens[i+1].text != "(" {
			continue
		}
		closeIdx := matchingParen(tokens, i+1)
		if closeIdx < 0 {
			continue
		}
		for _, arg := range splitArgs(tokens, i+2, closeIdx) {
			var lits []string
			depth := 0
			for j, tok := range arg {
				switch {
				case tok.kind == tokenPunct && (tok.text == "(" || tok.text == "[" || tok.text == "{"):
					depth++
				case tok.kind == tokenPunct && (tok.text == ")" || tok.text == "]" || tok.text == "}"):
					depth--
				case depth == 0 && tok.kind == tokenString:
					// At the start of the argument, or as a ternary branch
					// after ? / :. Strings in the condition (e.g.
					// route.name === "grain") are not keys.
					if j == 0 || (arg[j-1].kind == tokenPunct && (arg[j-1].text == "?" || arg[j-1].text == ":")) {
						lits = append(lits, tok.text)
					}
				}
			}
			if len(lits) > 0 {
				out = append(out, lits...)
				break
			}
		}
	}
	return out
}

// matchingParen returns the index of the ")" matching the "(" at openIdx.
func matchingParen(tokens []token, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(tokens); i++ {
		if tokens[i].kind != tokenPunct {
			continue
		}
		switch tokens[i].text {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// splitArgs splits the tokens between openIdx and closeIdx at top-level commas.
func splitArgs(tokens []token, start, end int) [][]token {
	var args [][]token
	depth := 0
	argStart := start
	for i := start; i < end; i++ {
		tok := tokens[i]
		if tok.kind == tokenPunct {
			switch tok.text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			case ",":
				if depth == 0 {
					args = append(args, tokens[argStart:i])
					argStart = i + 1
				}
			}
		}
	}
	args = append(args, tokens[argStart:end])
	return args
}

func lex(src string) []token {
	var tokens []token
	line := 1
	i := 0
	n := len(src)
	var prev token
	hasPrev := false
	emit := func(tok token) {
		tokens = append(tokens, tok)
		prev = tok
		hasPrev = true
	}
	for i < n {
		c := src[i]
		if c == '\n' {
			line++
			i++
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\f' || c == '\v' {
			i++
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			for i+1 < n && (src[i] != '*' || src[i+1] != '/') {
				if src[i] == '\n' {
					line++
				}
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			continue
		}
		if c == '/' && regexAllowed(prev, hasPrev) {
			if next, newLine, ok := skipRegex(src, i, line); ok {
				i = next
				line = newLine
				emit(token{kind: tokenOther, text: "regex", line: line})
				continue
			}
		}
		if c == '\'' || c == '"' {
			value, next, newLine, ok := readString(src, i, line)
			if ok {
				emit(token{kind: tokenString, text: value, line: line})
				i = next
				line = newLine
				continue
			}
			i++
			continue
		}
		if c == '`' {
			next, newLine := skipTemplate(src, i, line)
			i = next
			line = newLine
			emit(token{kind: tokenOther, text: "template", line: line})
			continue
		}
		if isIdentStart(c) {
			start := i
			i++
			for i < n && isIdentPart(src[i]) {
				i++
			}
			emit(token{kind: tokenIdent, text: src[start:i], line: line})
			continue
		}
		if c >= '0' && c <= '9' {
			for i < n && (isIdentPart(src[i]) || src[i] == '.') {
				i++
			}
			emit(token{kind: tokenOther, text: "number", line: line})
			continue
		}
		emit(token{kind: tokenPunct, text: string(c), line: line})
		i++
	}
	return tokens
}

func isIdentStart(c byte) bool {
	return c == '_' || c == '$' ||
		(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func regexAllowed(prev token, hasPrev bool) bool {
	if !hasPrev {
		return true
	}
	switch prev.kind {
	case tokenIdent:
		switch prev.text {
		case "return", "typeof", "case", "in", "of", "void", "delete",
			"throw", "new", "else", "do", "yield", "await", "instanceof":
			return true
		}
		return false
	case tokenPunct:
		switch prev.text {
		case "(", "[", "{", ",", ";", ":", "=", "!", "&", "|", "?", "+",
			"-", "*", "%", "^", "~", "<", ">":
			return true
		}
		return false
	default:
		return false
	}
}

// skipRegex skips a /.../flags literal starting at i. It reports ok=false when
// no closing slash is found on the line, in which case the caller treats the
// slash as an ordinary punctuation token (division).
func skipRegex(src string, i, line int) (int, int, bool) {
	n := len(src)
	i++
	inClass := false
	for i < n {
		c := src[i]
		if c == '\\' {
			if i+1 >= n {
				return i, line, false
			}
			i += 2
			continue
		}
		if c == '\n' {
			return i, line, false
		}
		if c == '[' {
			inClass = true
		} else if c == ']' {
			inClass = false
		} else if c == '/' && !inClass {
			i++
			for i < n && isIdentPart(src[i]) {
				i++
			}
			return i, line, true
		}
		i++
	}
	return i, line, false
}

func readString(src string, i, line int) (string, int, int, bool) {
	n := len(src)
	quote := src[i]
	i++
	var b strings.Builder
	for i < n {
		c := src[i]
		if c == quote {
			return b.String(), i + 1, line, true
		}
		if c == '\n' {
			return "", i, line, false
		}
		if c != '\\' {
			b.WriteByte(c)
			i++
			continue
		}
		i++
		if i >= n {
			return "", i, line, false
		}
		e := src[i]
		switch e {
		case 'n':
			b.WriteByte('\n')
			i++
		case 't':
			b.WriteByte('\t')
			i++
		case 'r':
			b.WriteByte('\r')
			i++
		case 'b':
			b.WriteByte('\b')
			i++
		case 'f':
			b.WriteByte('\f')
			i++
		case 'v':
			b.WriteByte('\v')
			i++
		case '0':
			b.WriteByte(0)
			i++
		case '\n':
			line++
			i++
		case '\r':
			i++
			if i < n && src[i] == '\n' {
				i++
			}
			line++
		case 'x':
			if i+2 < n {
				if v, ok := parseHex(src[i+1 : i+3]); ok {
					b.WriteRune(rune(v))
					i += 3
					continue
				}
			}
			b.WriteByte(e)
			i++
		case 'u':
			if i+1 < n && src[i+1] == '{' {
				end := strings.IndexByte(src[i+2:], '}')
				if end >= 0 {
					if v, ok := parseHex(src[i+2 : i+2+end]); ok {
						b.WriteRune(rune(v))
						i += 2 + end + 1
						continue
					}
				}
			} else if i+4 < n {
				if v, ok := parseHex(src[i+1 : i+5]); ok {
					b.WriteRune(rune(v))
					i += 5
					continue
				}
			}
			b.WriteByte(e)
			i++
		default:
			b.WriteByte(e)
			i++
		}
	}
	return "", i, line, false
}

func parseHex(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	v := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		var d int
		switch {
		case c >= '0' && c <= '9':
			d = int(c - '0')
		case c >= 'a' && c <= 'f':
			d = int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = int(c-'A') + 10
		default:
			return 0, false
		}
		v = v*16 + d
	}
	return v, true
}

func skipTemplate(src string, i, line int) (int, int) {
	n := len(src)
	i++
	for i < n {
		c := src[i]
		if c == '\\' {
			i++
			if i < n {
				if src[i] == '\n' {
					line++
				}
				i++
			}
			continue
		}
		if c == '`' {
			return i + 1, line
		}
		if c == '$' && i+1 < n && src[i+1] == '{' {
			i, line = skipTemplateExpr(src, i+2, line)
			continue
		}
		if c == '\n' {
			line++
		}
		i++
	}
	return i, line
}

func skipTemplateExpr(src string, i, line int) (int, int) {
	n := len(src)
	depth := 1
	for i < n && depth > 0 {
		c := src[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == '/' && i+1 < n && src[i+1] == '/':
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && src[i+1] == '*':
			i += 2
			for i+1 < n && (src[i] != '*' || src[i+1] != '/') {
				if src[i] == '\n' {
					line++
				}
				i++
			}
			if i+1 < n {
				i += 2
			}
		case c == '`':
			i, line = skipTemplate(src, i, line)
		case c == '\'' || c == '"':
			_, next, newLine, ok := readString(src, i, line)
			if ok {
				i = next
				line = newLine
			} else {
				i++
			}
		case c == '{':
			depth++
			i++
		case c == '}':
			depth--
			i++
		default:
			i++
		}
	}
	return i, line
}
