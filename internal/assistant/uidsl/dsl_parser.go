package uidsl

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// --- OpenUI-style compact DSL tokenizer, parser, and compiler ---

type dslTokKind int

const (
	dslTokEOF dslTokKind = iota
	dslTokNewline
	dslTokIdent
	dslTokPointer
	dslTokString
	dslTokNumber
	dslTokLParen
	dslTokRParen
	dslTokLBracket
	dslTokRBracket
	dslTokLBrace
	dslTokRBrace
	dslTokComma
	dslTokColon
	dslTokEqual
	dslTokSemi
)

type dslToken struct {
	kind dslTokKind
	val  string
	line int
}

func tokenizeUIDSL(src string) ([]dslToken, error) {
	var toks []dslToken
	line := 1
	i := 0
	for i < len(src) {
		tok, nextI, nextLine, emit, err := scanDSLStep(src, i, line)
		if err != nil {
			return nil, err
		}
		if emit {
			toks = append(toks, tok)
		}
		i = nextI
		line = nextLine
	}
	toks = append(toks, dslToken{kind: dslTokEOF, line: line})
	return toks, nil
}

func isDSLNumberStart(src string, i int) bool {
	ch := src[i]
	if ch >= '0' && ch <= '9' {
		return true
	}
	return ch == '-' && i+1 < len(src) && src[i+1] >= '0' && src[i+1] <= '9'
}

func isDSLCommentStart(src string, i int) bool {
	return src[i] == '#' || (src[i] == '/' && i+1 < len(src) && src[i+1] == '/')
}

func scanDSLStep(src string, i, line int) (dslToken, int, int, bool, error) {
	ch := src[i]
	switch {
	case ch == ' ' || ch == '\t' || ch == '\r':
		return dslToken{}, i + 1, line, false, nil
	case ch == '\n':
		return dslToken{kind: dslTokNewline, line: line}, i + 1, line + 1, true, nil
	case isDSLCommentStart(src, i):
		for i < len(src) && src[i] != '\n' {
			i++
		}
		return dslToken{}, i, line, false, nil
	case ch == '$' && i+1 < len(src) && src[i+1] == '/':
		return scanDSLPointer(src, i, line)
	case ch == '"' || ch == '\'':
		str, nextI, err := scanDSLString(src, i, line)
		if err != nil {
			return dslToken{}, 0, line, false, err
		}
		return dslToken{kind: dslTokString, val: str, line: line}, nextI, line, true, nil
	}
	if punct, ok := dslPunctToken(ch, line); ok {
		return punct, i + 1, line, true, nil
	}
	if isDSLNumberStart(src, i) {
		num, nextI := scanDSLNumber(src, i)
		return dslToken{kind: dslTokNumber, val: num, line: line}, nextI, line, true, nil
	}
	if isDSLIdentStart(ch) {
		j := i + 1
		for j < len(src) && isDSLIdentCont(src[j]) {
			j++
		}
		return dslToken{kind: dslTokIdent, val: src[i:j], line: line}, j, line, true, nil
	}
	return dslToken{}, 0, line, false, newErr(fmt.Sprintf("unexpected character %q in UI DSL on line %d", ch, line))
}

func dslPunctToken(ch byte, line int) (dslToken, bool) {
	switch ch {
	case '(':
		return dslToken{kind: dslTokLParen, line: line}, true
	case ')':
		return dslToken{kind: dslTokRParen, line: line}, true
	case '[':
		return dslToken{kind: dslTokLBracket, line: line}, true
	case ']':
		return dslToken{kind: dslTokRBracket, line: line}, true
	case '{':
		return dslToken{kind: dslTokLBrace, line: line}, true
	case '}':
		return dslToken{kind: dslTokRBrace, line: line}, true
	case ',':
		return dslToken{kind: dslTokComma, line: line}, true
	case ':':
		return dslToken{kind: dslTokColon, line: line}, true
	case '=':
		return dslToken{kind: dslTokEqual, line: line}, true
	case ';':
		return dslToken{kind: dslTokSemi, line: line}, true
	default:
		return dslToken{}, false
	}
}

func scanDSLString(src string, start, line int) (string, int, error) {
	quote := src[start]
	var out strings.Builder
	i := start + 1
	for i < len(src) {
		ch := src[i]
		if ch == quote {
			return out.String(), i + 1, nil
		}
		if ch == '\\' && i+1 < len(src) {
			i++
			switch src[i] {
			case 'n':
				out.WriteByte('\n')
			case 'r':
				out.WriteByte('\r')
			case 't':
				out.WriteByte('\t')
			case '\\', '"', '\'':
				out.WriteByte(src[i])
			default:
				out.WriteByte(src[i])
			}
			i++
			continue
		}
		if ch == '\n' {
			return "", 0, newErr(fmt.Sprintf("unterminated string literal in UI DSL on line %d", line))
		}
		out.WriteByte(ch)
		i++
	}
	return "", 0, newErr(fmt.Sprintf("unterminated string literal in UI DSL on line %d", line))
}

func scanDSLNumber(src string, start int) (string, int) {
	i := start
	if src[i] == '-' {
		i++
	}
	for i < len(src) && src[i] >= '0' && src[i] <= '9' {
		i++
	}
	if i < len(src) && src[i] == '.' {
		i++
		for i < len(src) && src[i] >= '0' && src[i] <= '9' {
			i++
		}
	}
	return src[start:i], i
}

func isDSLIdentStart(ch byte) bool {
	return unicode.IsLetter(rune(ch)) || ch == '_'
}

func isDSLIdentCont(ch byte) bool {
	return isDSLIdentStart(ch) || (ch >= '0' && ch <= '9') || ch == '-'
}

type dslParser struct {
	toks []dslToken
	pos  int
}

type dslStmt struct {
	assign    string
	assignPtr string
	expr      dslExpr
}

type dslExpr interface {
	isDSLExpr()
}

type (
	dslLiteralExpr struct{ val any }
	dslIdentExpr   struct{ name string }
	dslPointerExpr struct{ path string }
	dslListExpr    struct{ items []dslExpr }
	dslMapExpr     struct{ entries []dslMapEntry }
	dslMapEntry    struct {
		key string
		val dslExpr
	}
)

type dslCallExpr struct {
	name  string
	pos   []dslExpr
	named []dslMapEntry
}

func (dslLiteralExpr) isDSLExpr() {}
func (dslIdentExpr) isDSLExpr()   {}
func (dslPointerExpr) isDSLExpr() {}
func (dslListExpr) isDSLExpr()    {}
func (dslMapExpr) isDSLExpr()     {}
func (dslCallExpr) isDSLExpr()    {}

func (p *dslParser) peek() dslToken {
	if p.pos >= len(p.toks) {
		return dslToken{kind: dslTokEOF}
	}
	return p.toks[p.pos]
}

func (p *dslParser) peekAt(offset int) dslToken {
	if p.pos+offset >= len(p.toks) {
		return dslToken{kind: dslTokEOF}
	}
	return p.toks[p.pos+offset]
}

func (p *dslParser) next() dslToken {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *dslParser) skipSep() {
	for {
		k := p.peek().kind
		if k == dslTokNewline || k == dslTokSemi {
			p.pos++
			continue
		}
		return
	}
}

func (p *dslParser) parseProgram() ([]dslStmt, error) {
	var stmts []dslStmt
	for {
		p.skipSep()
		if p.peek().kind == dslTokEOF {
			break
		}
		var assign, assignPtr string
		if p.peek().kind == dslTokPointer && p.peekAt(1).kind == dslTokEqual {
			assignPtr = p.next().val
			p.next()
		} else if p.peek().kind == dslTokIdent && p.peekAt(1).kind == dslTokEqual {
			assign = p.next().val
			p.next()
		}
		expr, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, dslStmt{assign: assign, assignPtr: assignPtr, expr: expr})
		if p.peek().kind != dslTokEOF && p.peek().kind != dslTokNewline && p.peek().kind != dslTokSemi {
			return nil, newErr(fmt.Sprintf("unexpected token %q on line %d in UI DSL", p.peek().val, p.peek().line))
		}
	}
	return stmts, nil
}

func (p *dslParser) parseExpr() (dslExpr, error) {
	tok := p.peek()
	switch tok.kind {
	case dslTokString:
		p.next()
		return dslLiteralExpr{val: tok.val}, nil
	case dslTokPointer:
		p.next()
		return dslPointerExpr{path: tok.val}, nil
	case dslTokNumber:
		p.next()
		f, err := strconv.ParseFloat(tok.val, 64)
		if err != nil {
			return nil, newErr(fmt.Sprintf("invalid number %q on line %d", tok.val, tok.line))
		}
		return dslLiteralExpr{val: f}, nil
	case dslTokLBracket:
		return p.parseList()
	case dslTokLBrace:
		return p.parseMap()
	case dslTokIdent:
		p.next()
		if p.peek().kind == dslTokLParen {
			return p.parseCall(tok.val)
		}
		switch tok.val {
		case "true":
			return dslLiteralExpr{val: true}, nil
		case "false":
			return dslLiteralExpr{val: false}, nil
		case "null", "nil":
			return dslLiteralExpr{val: nil}, nil
		default:
			return dslIdentExpr{name: tok.val}, nil
		}
	default:
		return nil, newErr(fmt.Sprintf("unexpected token on line %d in UI DSL", tok.line))
	}
}

func (p *dslParser) parseList() (dslExpr, error) {
	p.next() // [
	var items []dslExpr
	for {
		p.skipSep()
		if p.peek().kind == dslTokRBracket {
			p.next()
			return dslListExpr{items: items}, nil
		}
		if p.peek().kind == dslTokEOF {
			return nil, newErr("unterminated list '[' in UI DSL")
		}
		expr, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		items = append(items, expr)
		p.skipSep()
		if p.peek().kind == dslTokComma {
			p.next()
		}
	}
}

func (p *dslParser) parseMap() (dslExpr, error) {
	p.next() // {
	var entries []dslMapEntry
	for {
		p.skipSep()
		if p.peek().kind == dslTokRBrace {
			p.next()
			return dslMapExpr{entries: entries}, nil
		}
		if p.peek().kind == dslTokEOF {
			return nil, newErr("unterminated map '{' in UI DSL")
		}
		kt := p.next()
		if kt.kind != dslTokString && kt.kind != dslTokIdent {
			return nil, newErr(fmt.Sprintf("expected map key on line %d in UI DSL", kt.line))
		}
		if p.peek().kind != dslTokColon {
			return nil, newErr(fmt.Sprintf("expected ':' after map key %q on line %d", kt.val, kt.line))
		}
		p.next()
		val, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		entries = append(entries, dslMapEntry{key: kt.val, val: val})
		p.skipSep()
		if p.peek().kind == dslTokComma {
			p.next()
		}
	}
}

func (p *dslParser) parseCall(name string) (dslExpr, error) {
	p.next() // (
	call := dslCallExpr{name: name}
	for {
		p.skipSep()
		if p.peek().kind == dslTokRParen {
			p.next()
			return call, nil
		}
		if p.peek().kind == dslTokEOF {
			return nil, newErr(fmt.Sprintf("unterminated call %s(...) in UI DSL", name))
		}
		if p.peek().kind == dslTokIdent && p.peekAt(1).kind == dslTokEqual {
			k := p.next().val
			p.next() // =
			val, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			call.named = append(call.named, dslMapEntry{key: k, val: val})
		} else {
			arg, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			call.pos = append(call.pos, arg)
		}
		p.skipSep()
		if p.peek().kind == dslTokComma {
			p.next()
		}
	}
}
