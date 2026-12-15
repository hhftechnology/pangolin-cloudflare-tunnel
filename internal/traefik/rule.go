package traefik

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// RuleHosts is what a router rule says about hostnames.
type RuleHosts struct {
	// Hosts lists the lowercase names from Host matchers that are not negated.
	Hosts []string
	// Pattern is true when the rule matches hosts with HostRegexp, which
	// cannot be published as a fixed tunnel hostname.
	Pattern bool
}

const maxRuleLength = 16 << 10

// ParseRule extracts hostnames from a Traefik v2 or v3 router rule such as
//
//	Host(`app.example.com`) && PathPrefix(`/api`)
//
// It accepts backtick and double-quoted strings, nested parentheses, the
// operators &&, || and !, and matchers with several arguments as in v2.
func ParseRule(rule string) (RuleHosts, error) {
	if len(rule) > maxRuleLength {
		return RuleHosts{}, errors.New("rule is too long")
	}
	p := &ruleParser{src: rule}
	p.next()
	if err := p.expr(false, 0); err != nil {
		return RuleHosts{}, err
	}
	if p.tok.kind != tokEOF {
		return RuleHosts{}, p.errorf("unexpected %q", p.tok.text)
	}
	return p.out, nil
}

type tokKind int

const (
	tokEOF tokKind = iota
	tokIdent
	tokString
	tokLParen
	tokRParen
	tokComma
	tokAnd
	tokOr
	tokNot
)

type token struct {
	kind tokKind
	text string
	pos  int
}

type ruleParser struct {
	src  string
	pos  int
	tok  token
	err  error
	out  RuleHosts
	seen map[string]bool
}

const maxDepth = 64

func (p *ruleParser) errorf(format string, args ...any) error {
	return fmt.Errorf("rule position %d: %s", p.tok.pos, fmt.Sprintf(format, args...))
}

func (p *ruleParser) next() {
	for p.pos < len(p.src) && unicode.IsSpace(rune(p.src[p.pos])) {
		p.pos++
	}
	start := p.pos
	if p.pos >= len(p.src) {
		p.tok = token{kind: tokEOF, pos: start}
		return
	}
	c := p.src[p.pos]
	two := ""
	if p.pos+1 < len(p.src) {
		two = p.src[p.pos : p.pos+2]
	}
	switch {
	case c == '(':
		p.pos++
		p.tok = token{tokLParen, "(", start}
	case c == ')':
		p.pos++
		p.tok = token{tokRParen, ")", start}
	case c == ',':
		p.pos++
		p.tok = token{tokComma, ",", start}
	case two == "&&":
		p.pos += 2
		p.tok = token{tokAnd, "&&", start}
	case two == "||":
		p.pos += 2
		p.tok = token{tokOr, "||", start}
	case c == '!':
		p.pos++
		p.tok = token{tokNot, "!", start}
	case c == '`':
		end := strings.IndexByte(p.src[p.pos+1:], '`')
		if end < 0 {
			p.fail(start, "unterminated string")
			return
		}
		p.tok = token{tokString, p.src[p.pos+1 : p.pos+1+end], start}
		p.pos += end + 2
	case c == '"':
		i := p.pos + 1
		for i < len(p.src) && p.src[i] != '"' {
			if p.src[i] == '\\' {
				i++
			}
			i++
		}
		if i >= len(p.src) {
			p.fail(start, "unterminated string")
			return
		}
		s, err := strconv.Unquote(p.src[p.pos : i+1])
		if err != nil {
			p.fail(start, "invalid string")
			return
		}
		p.tok = token{tokString, s, start}
		p.pos = i + 1
	case isIdentByte(c):
		for p.pos < len(p.src) && isIdentByte(p.src[p.pos]) {
			p.pos++
		}
		p.tok = token{tokIdent, p.src[start:p.pos], start}
	default:
		p.fail(start, fmt.Sprintf("unexpected character %q", c))
	}
}

func (p *ruleParser) fail(pos int, msg string) {
	p.tok = token{kind: tokEOF, pos: pos}
	if p.err == nil {
		p.err = fmt.Errorf("rule position %d: %s", pos, msg)
	}
	p.pos = len(p.src)
}

func isIdentByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// expr := term ('||' term)*
func (p *ruleParser) expr(negated bool, depth int) error {
	if err := p.term(negated, depth); err != nil {
		return err
	}
	for p.tok.kind == tokOr {
		p.next()
		if err := p.term(negated, depth); err != nil {
			return err
		}
	}
	return p.err
}

// term := factor ('&&' factor)*
func (p *ruleParser) term(negated bool, depth int) error {
	if err := p.factor(negated, depth); err != nil {
		return err
	}
	for p.tok.kind == tokAnd {
		p.next()
		if err := p.factor(negated, depth); err != nil {
			return err
		}
	}
	return p.err
}

// factor := '!' factor | '(' expr ')' | matcher
func (p *ruleParser) factor(negated bool, depth int) error {
	if p.err != nil {
		return p.err
	}
	if depth > maxDepth {
		return p.errorf("rule is nested too deeply")
	}
	switch p.tok.kind {
	case tokNot:
		p.next()
		return p.factor(!negated, depth+1)
	case tokLParen:
		p.next()
		if err := p.expr(negated, depth+1); err != nil {
			return err
		}
		if p.tok.kind != tokRParen {
			return p.errorf("expected )")
		}
		p.next()
		return p.err
	case tokIdent:
		return p.matcher(negated)
	default:
		if p.err != nil {
			return p.err
		}
		return p.errorf("expected a matcher")
	}
}

func (p *ruleParser) matcher(negated bool) error {
	name := p.tok.text
	p.next()
	if p.tok.kind != tokLParen {
		return p.errorf("expected ( after %s", name)
	}
	p.next()
	var args []string
	for p.tok.kind != tokRParen {
		if p.tok.kind != tokString {
			if p.err != nil {
				return p.err
			}
			return p.errorf("expected a string argument for %s", name)
		}
		args = append(args, p.tok.text)
		p.next()
		if p.tok.kind == tokComma {
			p.next()
			if p.tok.kind == tokRParen {
				return p.errorf("unexpected , before ) in %s", name)
			}
			continue
		}
		if p.tok.kind != tokRParen {
			if p.err != nil {
				return p.err
			}
			return p.errorf("expected , or ) in %s", name)
		}
	}
	p.next()
	if negated {
		return p.err
	}
	switch strings.ToLower(name) {
	case "host":
		if len(args) == 0 {
			return p.errorf("Host needs a hostname")
		}
		for _, a := range args {
			h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(a)), ".")
			if h == "" {
				continue
			}
			if p.seen == nil {
				p.seen = map[string]bool{}
			}
			if !p.seen[h] {
				p.seen[h] = true
				p.out.Hosts = append(p.out.Hosts, h)
			}
		}
	case "hostregexp":
		for _, a := range args {
			names := pangolinWildcard(a)
			if names == nil {
				p.out.Pattern = true
			}
			for _, h := range names {
				if p.seen == nil {
					p.seen = map[string]bool{}
				}
				if !p.seen[h] {
					p.seen[h] = true
					p.out.Hosts = append(p.out.Hosts, h)
				}
			}
		}
	}
	return p.err
}

// wildcardRule matches the two HostRegexp patterns Pangolin 1.28 writes for
// a wildcard resource: ^[^.]+\.apps\.example\.com$ and, when the resource also
// answers on its base name, ^([^.]+\.)?apps\.example\.com$.
var wildcardRule = regexp.MustCompile(`^\^(\[\^\.\]\+\\\.|\(\[\^\.\]\+\\\.\)\?)((?:[a-z0-9_-]+\\\.)+[a-z0-9_-]+)\$$`)

// pangolinWildcard returns the names a Pangolin wildcard pattern stands for,
// such as *.apps.example.com, or nil for any other pattern.
func pangolinWildcard(pattern string) []string {
	m := wildcardRule.FindStringSubmatch(strings.ToLower(strings.TrimSpace(pattern)))
	if m == nil {
		return nil
	}
	base := strings.ReplaceAll(m[2], `\.`, ".")
	if strings.HasPrefix(m[1], "(") {
		return []string{"*." + base, base}
	}
	return []string{"*." + base}
}
