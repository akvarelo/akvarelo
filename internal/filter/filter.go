// Package filter parses the advanced filter expressions the UI accepts and
// turns them into something two different backends can use: an evaluator for
// the in-memory demo store, and parameterised SQL for ClickHouse.
//
// The grammar accepts two dialects for the same thing, because the people who
// use this tool arrive from two directions. Akvorado/SQL spelling:
//
//	Port = 445 AND SrcGroup = Clients-Office
//	SrcAddr IN 192.0.2.0/24 AND NOT DstScope = internal
//
// and Wireshark display-filter spelling, which most network engineers have in
// their fingers:
//
//	tcp.dstport == 445 && ip.src == 192.0.2.0/24
//	ip.addr == 192.0.2.10 || dns.qry.name contains "corp"
//
// Both parse to the same tree. This is deliberately our own grammar rather
// than Akvorado's parser: Akvorado is AGPL-3.0 and importing it would place
// Akvarelo under the AGPL too.
//
// Only known field names are accepted and values are never interpolated into
// SQL - that is what keeps "no free SQL from the browser" true.
package filter

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"
)

// Kind is the value type a field expects.
type Kind int

const (
	KindString Kind = iota
	KindNumber
	KindAddr
)

// Field is one queryable column.
type Field struct {
	Name string
	Kind Kind
	// Column is the ClickHouse column behind this field. Empty means the
	// value is derived in Go and cannot be pushed into SQL.
	Column string
}

// fields is the whitelist. Nothing outside it is accepted, which is what makes
// the expressions safe to accept from a browser.
var fields = []Field{
	{"SrcAddr", KindAddr, "SrcAddr"},
	{"DstAddr", KindAddr, "DstAddr"},
	{"SrcName", KindString, ""},
	{"DstName", KindString, ""},
	{"SrcGroup", KindString, "SrcNetName"},
	{"DstGroup", KindString, "DstNetName"},
	{"SrcSite", KindString, "SrcNetSite"},
	{"DstSite", KindString, "DstNetSite"},
	{"SrcRole", KindString, "SrcNetRole"},
	{"DstRole", KindString, "DstNetRole"},
	{"SrcScope", KindString, ""},
	{"DstScope", KindString, ""},
	{"Port", KindNumber, "DstPort"},
	{"Proto", KindString, "Proto"},
	{"Service", KindString, ""},
	{"Bytes", KindNumber, "Bytes"},
	// Exporter is the device that reported the flow (column ExporterName).
	// Pick one when two exporters see the same traffic, or it counts twice.
	{"Exporter", KindString, "ExporterName"},
	// Path: local, routed, firewall or internet; SrcGw/DstGw: fw, core or ext.
	{"SrcAS", KindNumber, "SrcAS"},
	{"DstAS", KindNumber, "DstAS"},
	{"Path", KindString, ""},
	{"SrcGw", KindString, ""},
	{"DstGw", KindString, ""},
}

// pairFields match either end of a flow. ip.addr in Wireshark works that way,
// and "anything involving this host" is the question people actually ask.
var pairFields = map[string][2]string{
	"addr":  {"SrcAddr", "DstAddr"},
	"name":  {"SrcName", "DstName"},
	"group": {"SrcGroup", "DstGroup"},
	"site":  {"SrcSite", "DstSite"},
	"role":  {"SrcRole", "DstRole"},
	"scope": {"SrcScope", "DstScope"},
	"gw":    {"SrcGw", "DstGw"},
	"as":    {"SrcAS", "DstAS"},
}

// aliases accept Akvorado's column names and Wireshark's field names for the
// same thing. The value is the canonical field; impliedProto is set where the
// Wireshark name carries a protocol with it, so tcp.dstport == 53 does not
// quietly match DNS over UDP.
type alias struct {
	field        string
	impliedProto string
}

var aliases = map[string]alias{
	// Akvorado column names
	"srcnetname": {field: "SrcGroup"},
	"dstnetname": {field: "DstGroup"},
	"srcnetsite": {field: "SrcSite"},
	"dstnetsite": {field: "DstSite"},
	"srcnetrole": {field: "SrcRole"},
	"dstnetrole": {field: "DstRole"},
	"dstport":    {field: "Port"},

	// Wireshark display-filter names
	"ip.src":      {field: "SrcAddr"},
	"ip.dst":      {field: "DstAddr"},
	"ipv6.src":    {field: "SrcAddr"},
	"ipv6.dst":    {field: "DstAddr"},
	"ip.addr":     {field: "Addr"},
	"ipv6.addr":   {field: "Addr"},
	"tcp.dstport": {field: "Port", impliedProto: "tcp"},
	"tcp.port":    {field: "Port", impliedProto: "tcp"},
	"udp.dstport": {field: "Port", impliedProto: "udp"},
	"udp.port":    {field: "Port", impliedProto: "udp"},
	"frame.len":   {field: "Bytes"},
	"ip.proto":    {field: "Proto"},
}

// oldPaths maps former values of Path, for saved filters and links.
var oldPaths = map[string]string{"fw": "firewall", "core": "routed"}

// unsupported names a field Wireshark has and Akvarelo does not, so the error
// says why instead of "unknown field".
var unsupported = map[string]string{
	"tcp.srcport": "Akvarelo aggregates the destination port only; source ports are not kept",
	"udp.srcport": "Akvarelo aggregates the destination port only; source ports are not kept",
	"tcp.flags":   "flow records carry no TCP flags",
	"eth.src":     "flow records carry no MAC addresses",
	"eth.dst":     "flow records carry no MAC addresses",
	"eth.addr":    "flow records carry no MAC addresses",
	"frame.time":  "use the time window instead",
}

var byName = func() map[string]Field {
	m := make(map[string]Field, len(fields))
	for _, f := range fields {
		m[strings.ToLower(f.Name)] = f
	}
	return m
}()

// Fields lists the accepted field names, for the UI's help text.
func Fields() []Field {
	out := append([]Field(nil), fields...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func lookupField(name string) (Field, string, bool) {
	key := strings.ToLower(name)
	proto := ""
	if a, ok := aliases[key]; ok {
		key = strings.ToLower(a.field)
		proto = a.impliedProto
	}
	f, ok := byName[key]
	return f, proto, ok
}

// lookupPair resolves a field that matches either end of the flow.
func lookupPair(name string) ([2]Field, bool) {
	key := strings.ToLower(name)
	if a, ok := aliases[key]; ok {
		key = strings.ToLower(a.field)
	}
	names, ok := pairFields[key]
	if !ok {
		return [2]Field{}, false
	}
	return [2]Field{byName[strings.ToLower(names[0])], byName[strings.ToLower(names[1])]}, true
}

// PairFields lists the either-end field names for the UI help.
func PairFields() []string {
	out := make([]string, 0, len(pairFields))
	for name := range pairFields {
		out = append(out, strings.ToUpper(name[:1])+name[1:])
	}
	sort.Strings(out)
	return out
}

// Row supplies one flow record to the evaluator. Package flow
// implements it for the records of every store.
type Row interface {
	FilterString(field string) string
	FilterNumber(field string) int64
}

// Expr is a parsed filter expression.
type Expr interface {
	// Match evaluates the expression against one record.
	Match(Row) bool
	// SQL renders the expression as a parameterised predicate.
	SQL() (string, []any, error)
	String() string
}

// Parse turns an expression into an Expr. An empty string yields a nil Expr,
// which every caller treats as "no filter".
func Parse(input string) (Expr, error) {
	if strings.TrimSpace(input) == "" {
		return nil, nil
	}
	p := &parser{lex: lex(input)}
	e, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if tok := p.peek(); tok.kind != tokenEOF {
		return nil, p.errorAt(tok, "unexpected %s", tok.describe())
	}
	return e, nil
}

// Match is a nil-safe helper: a nil expression matches everything.
func Match(e Expr, r Row) bool {
	if e == nil {
		return true
	}
	return e.Match(r)
}

/* ---------- AST ---------- */

type andExpr struct{ L, R Expr }
type orExpr struct{ L, R Expr }
type notExpr struct{ X Expr }

func (e andExpr) Match(r Row) bool { return e.L.Match(r) && e.R.Match(r) }
func (e orExpr) Match(r Row) bool  { return e.L.Match(r) || e.R.Match(r) }
func (e notExpr) Match(r Row) bool { return !e.X.Match(r) }

func (e andExpr) String() string { return "(" + e.L.String() + " AND " + e.R.String() + ")" }
func (e orExpr) String() string  { return "(" + e.L.String() + " OR " + e.R.String() + ")" }
func (e notExpr) String() string { return "NOT " + e.X.String() }

func binarySQL(l, r Expr, op string) (string, []any, error) {
	ls, la, err := l.SQL()
	if err != nil {
		return "", nil, err
	}
	rs, ra, err := r.SQL()
	if err != nil {
		return "", nil, err
	}
	return "(" + ls + " " + op + " " + rs + ")", append(la, ra...), nil
}

func (e andExpr) SQL() (string, []any, error) { return binarySQL(e.L, e.R, "AND") }
func (e orExpr) SQL() (string, []any, error)  { return binarySQL(e.L, e.R, "OR") }

func (e notExpr) SQL() (string, []any, error) {
	s, a, err := e.X.SQL()
	if err != nil {
		return "", nil, err
	}
	return "NOT " + s, a, nil
}

// value is one literal on the right-hand side.
type value struct {
	str    string
	num    int64
	prefix netip.Prefix
	isNum  bool
	isPfx  bool
}

func (v value) String() string {
	if v.isPfx {
		return v.prefix.String()
	}
	if v.isNum {
		return fmt.Sprintf("%d", v.num)
	}
	if strings.ContainsAny(v.str, " \t()") {
		return `"` + v.str + `"`
	}
	return v.str
}

// compare is a single field/operator/values triple.
type compare struct {
	field  Field
	op     string // "=", "!=", "<", ">", "<=", ">=", "IN", "NOT IN", "LIKE", "CONTAINS"
	values []value
}

func (c compare) String() string {
	parts := make([]string, len(c.values))
	for i, v := range c.values {
		parts[i] = v.String()
	}
	rhs := parts[0]
	if strings.HasSuffix(c.op, "IN") {
		rhs = "(" + strings.Join(parts, ", ") + ")"
		if len(c.values) == 1 && c.values[0].isPfx {
			rhs = parts[0] // a single prefix needs no parentheses
		}
	}
	return c.field.Name + " " + c.op + " " + rhs
}

func (c compare) Match(r Row) bool {
	switch c.op {
	case "!=":
		return !compare{c.field, "=", c.values}.Match(r)
	case "NOT IN":
		return !compare{c.field, "IN", c.values}.Match(r)
	}

	if c.field.Kind == KindNumber {
		got := r.FilterNumber(c.field.Name)
		if isOrdering(c.op) {
			want := c.values[0].num
			switch c.op {
			case "<":
				return got < want
			case ">":
				return got > want
			case "<=":
				return got <= want
			case ">=":
				return got >= want
			}
		}
		for _, v := range c.values {
			if v.isNum && v.num == got {
				return true
			}
		}
		return false
	}

	got := r.FilterString(c.field.Name)
	for _, v := range c.values {
		switch {
		case c.op == "CONTAINS":
			if strings.Contains(strings.ToLower(got), strings.ToLower(v.str)) {
				return true
			}
		case c.op == "LIKE":
			if likeMatch(got, v.str) {
				return true
			}
		case v.isPfx:
			if addr, err := netip.ParseAddr(got); err == nil && v.prefix.Contains(addr) {
				return true
			}
		case strings.EqualFold(got, v.str),
			c.field.Name == "Path" && got != "" && got == oldPaths[strings.ToLower(v.str)]:
			return true
		}
	}
	return false
}

func (c compare) SQL() (string, []any, error) {
	if c.field.Column == "" {
		return "", nil, fmt.Errorf("%s is derived in Akvarelo and cannot be pushed into the database yet", c.field.Name)
	}
	switch c.op {
	case "=", "!=", "<", ">", "<=", ">=":
		return c.field.Column + " " + c.op + " ?", []any{c.values[0].arg()}, nil
	case "LIKE":
		return c.field.Column + " LIKE ?", []any{c.values[0].str}, nil
	case "CONTAINS":
		return "positionCaseInsensitive(" + c.field.Column + ", ?) > 0", []any{c.values[0].str}, nil
	case "IN", "NOT IN":
		if len(c.values) == 1 && c.values[0].isPfx {
			// ClickHouse has isIPAddressInRange for exactly this.
			op := "isIPAddressInRange(IPv6NumToString(%s), ?)"
			if c.op == "NOT IN" {
				op = "NOT " + op
			}
			return fmt.Sprintf(op, c.field.Column), []any{c.values[0].prefix.String()}, nil
		}
		args := make([]any, len(c.values))
		marks := make([]string, len(c.values))
		for i, v := range c.values {
			args[i] = v.arg()
			marks[i] = "?"
		}
		return c.field.Column + " " + c.op + " (" + strings.Join(marks, ", ") + ")", args, nil
	}
	return "", nil, fmt.Errorf("operator %q has no SQL form", c.op)
}

func (v value) arg() any {
	if v.isNum {
		return v.num
	}
	if v.isPfx {
		return v.prefix.String()
	}
	return v.str
}

// isOrdering reports whether an operator compares magnitude, which only makes
// sense for numbers.
func isOrdering(op string) bool {
	switch op {
	case "<", ">", "<=", ">=":
		return true
	}
	return false
}

// likeMatch implements SQL-style LIKE with % and _, case-insensitive.
func likeMatch(got, pattern string) bool {
	g, p := strings.ToLower(got), strings.ToLower(pattern)
	var match func(gi, pi int) bool
	match = func(gi, pi int) bool {
		for pi < len(p) {
			switch p[pi] {
			case '%':
				for k := gi; k <= len(g); k++ {
					if match(k, pi+1) {
						return true
					}
				}
				return false
			case '_':
				if gi >= len(g) {
					return false
				}
				gi++
				pi++
			default:
				if gi >= len(g) || g[gi] != p[pi] {
					return false
				}
				gi++
				pi++
			}
		}
		return gi == len(g)
	}
	return match(0, 0)
}
