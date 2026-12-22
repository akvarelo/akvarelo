package filter

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"unicode"
)

type tokenKind int

const (
	tokenEOF tokenKind = iota
	tokenIdent
	tokenString
	tokenNumber
	tokenOp     // = != <> LIKE IN
	tokenLParen // (
	tokenRParen // )
	tokenComma
	tokenError
)

type token struct {
	kind tokenKind
	text string
	pos  int
}

func (t token) describe() string {
	switch t.kind {
	case tokenEOF:
		return "end of expression"
	case tokenError:
		return t.text
	default:
		return fmt.Sprintf("%q", t.text)
	}
}

// lex splits the input. The grammar is small enough that a single pass over
// the runes does the job.
func lex(input string) []token {
	var out []token
	runes := []rune(input)
	i := 0
	for i < len(runes) {
		c := runes[i]
		switch {
		case unicode.IsSpace(c):
			i++
		case c == '(':
			out = append(out, token{tokenLParen, "(", i})
			i++
		case c == ')':
			out = append(out, token{tokenRParen, ")", i})
			i++
		case c == ',':
			out = append(out, token{tokenComma, ",", i})
			i++
		case c == '=':
			// "==" is Wireshark's spelling of "=".
			if i+1 < len(runes) && runes[i+1] == '=' {
				out = append(out, token{tokenOp, "=", i})
				i += 2
			} else {
				out = append(out, token{tokenOp, "=", i})
				i++
			}
		case c == '!' && i+1 < len(runes) && runes[i+1] == '=':
			out = append(out, token{tokenOp, "!=", i})
			i += 2
		case c == '!':
			out = append(out, token{tokenIdent, "NOT", i})
			i++
		case c == '&' && i+1 < len(runes) && runes[i+1] == '&':
			out = append(out, token{tokenIdent, "AND", i})
			i += 2
		case c == '|' && i+1 < len(runes) && runes[i+1] == '|':
			out = append(out, token{tokenIdent, "OR", i})
			i += 2
		case c == '{':
			out = append(out, token{tokenLParen, "{", i})
			i++
		case c == '}':
			out = append(out, token{tokenRParen, "}", i})
			i++
		case c == '<' && i+1 < len(runes) && runes[i+1] == '>':
			out = append(out, token{tokenOp, "!=", i})
			i += 2
		case c == '>' || c == '<':
			op := string(c)
			i++
			if i < len(runes) && runes[i] == '=' {
				op += "="
				i++
			}
			out = append(out, token{tokenOp, op, i - len(op)})
		case c == '"' || c == '\'':
			start := i
			quote := c
			i++
			var sb strings.Builder
			for i < len(runes) && runes[i] != quote {
				if runes[i] == '\\' && i+1 < len(runes) {
					i++
				}
				sb.WriteRune(runes[i])
				i++
			}
			if i >= len(runes) {
				return append(out, token{tokenError, "unterminated string", start})
			}
			i++ // closing quote
			out = append(out, token{tokenString, sb.String(), start})
		default:
			start := i
			// Bare words carry names, prefixes and numbers: 192.0.2.0/24,
			// Clients-Office, 445, node-exporter.
			for i < len(runes) && (unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]) ||
				strings.ContainsRune("._-:/%*", runes[i])) {
				i++
			}
			if i == start {
				return append(out, token{tokenError, fmt.Sprintf("unexpected character %q", string(c)), start})
			}
			word := string(runes[start:i])
			switch strings.ToUpper(word) {
			case "AND", "OR", "NOT", "IN", "LIKE", "CONTAINS":
				out = append(out, token{tokenIdent, strings.ToUpper(word), start})
			case "EQ":
				out = append(out, token{tokenOp, "=", start})
			case "NE":
				out = append(out, token{tokenOp, "!=", start})
			case "GT":
				out = append(out, token{tokenOp, ">", start})
			case "LT":
				out = append(out, token{tokenOp, "<", start})
			case "GE":
				out = append(out, token{tokenOp, ">=", start})
			case "LE":
				out = append(out, token{tokenOp, "<=", start})
			default:
				if _, err := strconv.ParseInt(word, 10, 64); err == nil {
					out = append(out, token{tokenNumber, word, start})
				} else {
					out = append(out, token{tokenIdent, word, start})
				}
			}
		}
	}
	return append(out, token{tokenEOF, "", len(runes)})
}

type parser struct {
	lex []token
	i   int
}

func (p *parser) peek() token { return p.lex[p.i] }

func (p *parser) next() token {
	t := p.lex[p.i]
	if t.kind != tokenEOF {
		p.i++
	}
	return t
}

func (p *parser) acceptKeyword(word string) bool {
	t := p.peek()
	if t.kind == tokenIdent && t.text == word {
		p.next()
		return true
	}
	return false
}

func (p *parser) errorAt(t token, format string, args ...any) error {
	return fmt.Errorf("%s at position %d", fmt.Sprintf(format, args...), t.pos+1)
}

func (p *parser) parseOr() (Expr, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.acceptKeyword("OR") {
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = orExpr{left, right}
	}
	return left, nil
}

func (p *parser) parseAnd() (Expr, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for p.acceptKeyword("AND") {
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		left = andExpr{left, right}
	}
	return left, nil
}

func (p *parser) parseUnary() (Expr, error) {
	if p.acceptKeyword("NOT") {
		x, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return notExpr{x}, nil
	}
	if p.peek().kind == tokenLParen {
		p.next()
		e, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != tokenRParen {
			return nil, p.errorAt(p.peek(), "missing closing parenthesis")
		}
		p.next()
		return e, nil
	}
	return p.parseCompare()
}

func (p *parser) parseCompare() (Expr, error) {
	nameTok := p.next()
	if nameTok.kind == tokenError {
		return nil, p.errorAt(nameTok, "%s", nameTok.text)
	}
	if nameTok.kind != tokenIdent {
		return nil, p.errorAt(nameTok, "expected a field name, got %s", nameTok.describe())
	}
	if why, ok := unsupported[strings.ToLower(nameTok.text)]; ok {
		return nil, p.errorAt(nameTok, "%s is not available: %s", nameTok.text, why)
	}

	// A field that matches either end of the flow, like Wireshark's ip.addr.
	if pair, ok := lookupPair(nameTok.text); ok {
		op, err := p.parseOperator()
		if err != nil {
			return nil, err
		}
		values, err := p.parseValues(pair[0], op)
		if err != nil {
			return nil, err
		}
		positive, negate := positiveOp(op)
		either := orExpr{
			compare{field: pair[0], op: positive, values: values},
			compare{field: pair[1], op: positive, values: values},
		}
		// Wireshark's ip.addr != x means "some address field is not x", which
		// is true for nearly every packet. Akvarelo reads it as "neither end
		// is x", which is what people mean.
		if negate {
			return notExpr{either}, nil
		}
		return either, nil
	}

	field, proto, ok := lookupField(nameTok.text)
	if !ok {
		return nil, p.errorAt(nameTok, "unknown field %q (known: %s)", nameTok.text, fieldList())
	}

	op, err := p.parseOperator()
	if err != nil {
		return nil, err
	}

	if isOrdering(op) && field.Kind != KindNumber {
		return nil, p.errorAt(nameTok, "%s is not a number, so %s does not apply to it", field.Name, op)
	}

	values, err := p.parseValues(field, op)
	if err != nil {
		return nil, err
	}
	expr := Expr(compare{field: field, op: op, values: values})

	// tcp.dstport carries the protocol with it, so it must not match UDP.
	if proto != "" {
		protoField, _, _ := lookupField("Proto")
		expr = andExpr{expr, compare{field: protoField, op: "=", values: []value{{str: proto}}}}
	}
	return expr, nil
}

// positiveOp splits a negated operator into its positive form plus a flag.
func positiveOp(op string) (string, bool) {
	switch op {
	case "!=":
		return "=", true
	case "NOT IN":
		return "IN", true
	}
	return op, false
}

func (p *parser) parseOperator() (string, error) {
	t := p.next()
	switch {
	case t.kind == tokenOp:
		return t.text, nil
	case t.kind == tokenIdent && t.text == "IN":
		return "IN", nil
	case t.kind == tokenIdent && t.text == "LIKE":
		return "LIKE", nil
	case t.kind == tokenIdent && t.text == "CONTAINS":
		return "CONTAINS", nil
	case t.kind == tokenIdent && t.text == "NOT":
		if p.acceptKeyword("IN") {
			return "NOT IN", nil
		}
		return "", p.errorAt(t, "expected IN after NOT")
	}
	return "", p.errorAt(t,
		"expected an operator (=, ==, !=, <, >, <=, >=, IN, LIKE, contains), got %s", t.describe())
}

func (p *parser) parseValues(field Field, op string) ([]value, error) {
	if strings.HasSuffix(op, "IN") && p.peek().kind == tokenLParen {
		p.next()
		var out []value
		for {
			v, err := p.parseValue(field)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			if p.peek().kind == tokenComma {
				p.next()
				continue
			}
			break
		}
		if p.peek().kind != tokenRParen {
			return nil, p.errorAt(p.peek(), "missing closing parenthesis in the value list")
		}
		p.next()
		return out, nil
	}

	v, err := p.parseValue(field)
	if err != nil {
		return nil, err
	}
	return []value{v}, nil
}

func (p *parser) parseValue(field Field) (value, error) {
	t := p.next()
	switch t.kind {
	case tokenError:
		return value{}, p.errorAt(t, "%s", t.text)
	case tokenNumber:
		n, err := strconv.ParseInt(t.text, 10, 64)
		if err != nil {
			return value{}, p.errorAt(t, "%q is not a number", t.text)
		}
		if field.Kind == KindString {
			return value{str: t.text}, nil
		}
		return value{num: n, isNum: true}, nil
	case tokenIdent, tokenString:
		if field.Kind == KindNumber {
			return value{}, p.errorAt(t, "%s expects a number, got %s", field.Name, t.describe())
		}
		if field.Kind == KindAddr {
			if pfx, err := netip.ParsePrefix(t.text); err == nil {
				return value{prefix: pfx, isPfx: true}, nil
			}
			if _, err := netip.ParseAddr(t.text); err != nil && t.kind == tokenIdent {
				return value{}, p.errorAt(t, "%s expects an address or a prefix, got %q", field.Name, t.text)
			}
		}
		return value{str: t.text}, nil
	}
	return value{}, p.errorAt(t, "expected a value, got %s", t.describe())
}

func fieldList() string {
	names := make([]string, 0, len(fields))
	for _, f := range Fields() {
		names = append(names, f.Name)
	}
	return strings.Join(names, ", ")
}
