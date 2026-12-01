package filter

import (
	"strings"
	"testing"
)

// row is a stand-in flow record for the evaluator tests.
type row map[string]any

func (r row) FilterString(f string) string {
	if v, ok := r[f].(string); ok {
		return v
	}
	return ""
}

func (r row) FilterNumber(f string) int64 {
	if v, ok := r[f].(int); ok {
		return int64(v)
	}
	return 0
}

func sample() row {
	return row{
		"SrcAddr": "10.20.20.15", "DstAddr": "10.20.10.10",
		"SrcName": "pc-office-05", "DstName": "dc01",
		"SrcGroup": "Clients-Office", "DstGroup": "Server-DC",
		"SrcSite": "HQ", "DstSite": "HQ",
		"SrcRole": "clients", "DstRole": "servers",
		"SrcScope": "internal", "DstScope": "internal",
		"Port": 445, "Proto": "tcp", "Service": "SMB", "Bytes": 90000,
	}
}

func TestMatches(t *testing.T) {
	cases := []struct {
		expr string
		want bool
	}{
		{"Port = 445", true},
		{"Port = 443", false},
		{"Port != 443", true},
		{"Service = SMB", true},
		{"service = smb", true}, // field and value are case-insensitive
		{"DstName = dc01 AND Port = 445", true},
		{"DstName = dc01 AND Port = 443", false},
		{"DstName = dc01 OR Port = 443", true},
		{"NOT Port = 443", true},
		{"NOT (Port = 445 OR Port = 443)", false},
		{"Port IN (445, 443, 139)", true},
		{"Port NOT IN (443, 139)", true},
		{"Service IN (SMB, LDAP)", true},
		{"SrcAddr IN 10.20.0.0/16", true},
		{"SrcAddr IN 10.30.0.0/16", false},
		{"SrcAddr NOT IN 10.30.0.0/16", true},
		{"SrcAddr = 10.20.20.15", true},
		{"DstName LIKE dc%", true},
		{"DstName LIKE %01", true},
		{"DstName LIKE dc0_", true},
		{"DstName LIKE srv%", false},
		{"SrcGroup = \"Clients-Office\"", true},
		{"DstScope = internal AND DstRole = servers", true},
		{"Bytes IN (90000)", true},
		{"Bytes > 50000", true},
		{"Bytes > 90000", false},
		{"Bytes >= 90000", true},
		{"Bytes < 100000", true},
		{"Bytes <= 90000", true},
		{"Port > 400 AND Port < 500", true},
		{"frame.len gt 50000", true},
		{"frame.len le 1000", false},
		// Precedence: AND binds tighter than OR.
		{"Port = 443 AND Service = LDAP OR Port = 445", true},
		{"Port = 445 OR Port = 443 AND Service = LDAP", true},
	}
	for _, c := range cases {
		e, err := Parse(c.expr)
		if err != nil {
			t.Errorf("%s: %v", c.expr, err)
			continue
		}
		if got := Match(e, sample()); got != c.want {
			t.Errorf("%s = %v, want %v (parsed as %s)", c.expr, got, c.want, e)
		}
	}
}

func TestEmptyMatchesEverything(t *testing.T) {
	e, err := Parse("   ")
	if err != nil || e != nil {
		t.Fatalf("empty expression: %v / %v", e, err)
	}
	if !Match(nil, sample()) {
		t.Error("a nil expression must match everything")
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct{ expr, contains string }{
		{"Nonsense = 1", "unknown field"},
		{"Port", "expected an operator"},
		{"Port =", "expected a value"},
		{"Port = abc", "expects a number"},
		{"(Port = 445", "missing closing parenthesis"},
		{"Port IN (445, 443", "missing closing parenthesis"},
		{"Port = 445 AND", "expected a field name"},
		{"SrcAddr IN notanaddress", "expects an address or a prefix"},
		{"Port = \"445", "unterminated string"},
		{"Port = 445 Port = 443", "unexpected"},
		{"Port NOT 443", "expected IN after NOT"},
		{"Service > 5", "not a number"},
		{"SrcGroup >= HQ", "not a number"},
		{"Port = 445 §", "unexpected character"},
	}
	for _, c := range cases {
		_, err := Parse(c.expr)
		if err == nil {
			t.Errorf("%s: expected an error", c.expr)
			continue
		}
		if !strings.Contains(err.Error(), c.contains) {
			t.Errorf("%s: error %q does not mention %q", c.expr, err, c.contains)
		}
		if !strings.Contains(err.Error(), "position") {
			t.Errorf("%s: error %q carries no position", c.expr, err)
		}
	}
}

// TestSQL: every value becomes a placeholder, so nothing from the browser ever
// reaches the database as text.
func TestSQL(t *testing.T) {
	cases := []struct {
		expr string
		sql  string
		args []any
	}{
		{"Port = 445", "DstPort = ?", []any{int64(445)}},
		{"SrcGroup = Clients-Office", "SrcNetName = ?", []any{"Clients-Office"}},
		{"Port IN (445, 443)", "DstPort IN (?, ?)", []any{int64(445), int64(443)}},
		{
			"Port = 445 AND SrcSite = HQ",
			"(DstPort = ? AND SrcNetSite = ?)",
			[]any{int64(445), "HQ"},
		},
		{"NOT Port = 445", "NOT DstPort = ?", []any{int64(445)}},
		{
			"SrcAddr IN 10.20.0.0/16",
			"isIPAddressInRange(IPv6NumToString(SrcAddr), ?)",
			[]any{"10.20.0.0/16"},
		},
		{"DstGroup LIKE Server%", "DstNetName LIKE ?", []any{"Server%"}},
		{"Bytes > 1000000", "Bytes > ?", []any{int64(1000000)}},
		{"Port <= 1024", "DstPort <= ?", []any{int64(1024)}},
	}
	for _, c := range cases {
		e, err := Parse(c.expr)
		if err != nil {
			t.Errorf("%s: %v", c.expr, err)
			continue
		}
		sql, args, err := e.SQL()
		if err != nil {
			t.Errorf("%s: %v", c.expr, err)
			continue
		}
		if sql != c.sql {
			t.Errorf("%s:\n got %s\nwant %s", c.expr, sql, c.sql)
		}
		if len(args) != len(c.args) {
			t.Errorf("%s: %d args, want %d", c.expr, len(args), len(c.args))
			continue
		}
		for i := range args {
			if args[i] != c.args[i] {
				t.Errorf("%s: arg %d = %v, want %v", c.expr, i, args[i], c.args[i])
			}
		}
		if strings.Contains(sql, "Clients-Office") || strings.Contains(sql, "HQ") {
			t.Errorf("%s: a value was interpolated into the SQL: %s", c.expr, sql)
		}
	}
}

// TestSQLRejectsDerivedFields: fields Akvarelo computes itself cannot be
// pushed down, and the message has to say so rather than produce broken SQL.
func TestSQLRejectsDerivedFields(t *testing.T) {
	e, err := Parse("Service = SMB")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.SQL(); err == nil {
		t.Fatal("Service has no column and must not produce SQL")
	} else if !strings.Contains(err.Error(), "Service") {
		t.Errorf("unhelpful message: %v", err)
	}
}

func TestFieldsAreListed(t *testing.T) {
	names := map[string]bool{}
	for _, f := range Fields() {
		names[f.Name] = true
	}
	for _, want := range []string{"SrcAddr", "DstAddr", "Port", "Service", "SrcSite", "DstRole"} {
		if !names[want] {
			t.Errorf("%s missing from the field list", want)
		}
	}
	// Akvorado's own column names work as aliases.
	for _, alias := range []string{"DstPort = 445", "SrcNetName = HQ", "DstNetSite = HQ"} {
		if _, err := Parse(alias); err != nil {
			t.Errorf("alias %q rejected: %v", alias, err)
		}
	}
}

// TestWiresharkDialect: the same question written the way a network engineer
// would type it into Wireshark must give the same answer.
func TestWiresharkDialect(t *testing.T) {
	pairs := []struct{ sql, wireshark string }{
		{"Port = 445", "tcp.dstport == 445"},
		{"SrcAddr = 10.20.20.15", "ip.src == 10.20.20.15"},
		{"DstAddr = 10.20.10.10", "ip.dst == 10.20.10.10"},
		{"SrcAddr IN 10.20.0.0/16", "ip.src == 10.20.0.0/16"},
		{"Port = 445 AND DstGroup = Server-DC", "tcp.dstport == 445 && DstGroup == Server-DC"},
		{"Port = 445 OR Port = 443", "tcp.dstport == 445 || tcp.dstport == 443"},
		{"NOT Port = 443", "!(tcp.dstport == 443)"},
		{"Port IN (445, 443)", "tcp.dstport in {445, 443}"},
		{"Bytes = 90000", "frame.len eq 90000"},
		{"Port != 443", "tcp.dstport ne 443"},
	}
	for _, c := range pairs {
		a, err := Parse(c.sql)
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		b, err := Parse(c.wireshark)
		if err != nil {
			t.Errorf("%s: %v", c.wireshark, err)
			continue
		}
		if got, want := Match(b, sample()), Match(a, sample()); got != want {
			t.Errorf("%q gives %v but %q gives %v", c.wireshark, got, c.sql, want)
		}
	}
}

// TestImpliedProtocol: tcp.dstport must not match the same port over UDP.
func TestImpliedProtocol(t *testing.T) {
	udp := sample()
	udp["Proto"] = "udp"
	udp["Port"] = 53

	tcpDNS := sample()
	tcpDNS["Proto"] = "tcp"
	tcpDNS["Port"] = 53

	e, err := Parse("udp.port == 53")
	if err != nil {
		t.Fatal(err)
	}
	if !Match(e, udp) {
		t.Error("udp.port == 53 must match UDP/53")
	}
	if Match(e, tcpDNS) {
		t.Error("udp.port == 53 must not match TCP/53")
	}

	// The plain field carries no protocol with it.
	plain, err := Parse("Port = 53")
	if err != nil {
		t.Fatal(err)
	}
	if !Match(plain, udp) || !Match(plain, tcpDNS) {
		t.Error("Port = 53 must match both protocols")
	}
}

// TestPairFields: Addr matches either end, and != means neither end - not
// Wireshark's "some field differs", which is true for almost everything.
func TestPairFields(t *testing.T) {
	r := sample() // 10.20.20.15 -> 10.20.10.10

	for _, expr := range []string{
		"Addr = 10.20.20.15", "Addr = 10.20.10.10",
		"ip.addr == 10.20.10.10", "Addr IN 10.20.0.0/16",
		"Group = Server-DC", "Group = Clients-Office", "Site = HQ",
	} {
		e, err := Parse(expr)
		if err != nil {
			t.Errorf("%s: %v", expr, err)
			continue
		}
		if !Match(e, r) {
			t.Errorf("%s should match", expr)
		}
	}

	notThere, err := Parse("Addr = 192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if Match(notThere, r) {
		t.Error("an address on neither end must not match")
	}

	// The Wireshark trap, deliberately not reproduced.
	neither, err := Parse("ip.addr != 10.20.10.10")
	if err != nil {
		t.Fatal(err)
	}
	if Match(neither, r) {
		t.Error("ip.addr != x must mean neither end is x")
	}
	away, err := Parse("ip.addr != 192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if !Match(away, r) {
		t.Error("ip.addr != x must match when x is on neither end")
	}
}

func TestContains(t *testing.T) {
	e, err := Parse(`DstName contains "dc"`)
	if err != nil {
		t.Fatal(err)
	}
	if !Match(e, sample()) {
		t.Error("contains should match dc01")
	}

	// A field that does have a column, so the SQL form can be checked.
	e, err = Parse(`DstGroup contains "dc"`)
	if err != nil {
		t.Fatal(err)
	}
	sql, args, err := e.SQL()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sql, "?") || len(args) != 1 || args[0] != "dc" {
		t.Errorf("contains SQL is not parameterised: %s %v", sql, args)
	}
}

// TestUnsupportedWiresharkFields explains itself rather than saying "unknown".
func TestUnsupportedWiresharkFields(t *testing.T) {
	for _, expr := range []string{"tcp.srcport == 1024", "eth.addr == aa:bb:cc:dd:ee:ff", "tcp.flags == 2"} {
		_, err := Parse(expr)
		if err == nil {
			t.Errorf("%s: expected an error", expr)
			continue
		}
		if strings.Contains(err.Error(), "unknown field") {
			t.Errorf("%s: unhelpful message %q", expr, err)
		}
		if !strings.Contains(err.Error(), "not available") {
			t.Errorf("%s: message should say it is not available: %q", expr, err)
		}
	}
}
