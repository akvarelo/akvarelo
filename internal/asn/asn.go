// Package asn loads the table of public address ranges and their
// autonomous systems (AS): NetFlow exporters without BGP send none.
package asn

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// URL is iptoasn.com's free table (public domain, updated hourly there).
const URL = "https://iptoasn.com/data/ip2asn-combined.tsv.gz"

const (
	prefixesHeader = "prefix,asn\n"
	namesHeader    = "asn,name\n"
)

// Download fetches the table and returns it as two CSV files with header:
// prefix,asn and asn,name.
func Download(ctx context.Context, url string) (prefixes, names []byte, ranges int, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, 0, err
	}
	resp, err := http.DefaultClient.Do(req) // honours HTTPS_PROXY
	if err != nil {
		return nil, nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, 0, fmt.Errorf("HTTP %s", resp.Status)
	}
	var r io.Reader = resp.Body
	if strings.HasSuffix(url, ".gz") {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, nil, 0, err
		}
		defer gz.Close()
		r = gz
	}
	prefixes, names, ranges, err = Convert(r)
	if err == nil && ranges < 1000 {
		err = fmt.Errorf("only %d ranges, not a full table", ranges)
	}
	return prefixes, names, ranges, err
}

// Convert reads iptoasn's TSV (range start, range end, AS number,
// country, description) and renders two CSV files with header. Ranges become CIDR
// prefixes; IPv4 ones as IPv4-mapped IPv6 (::ffff:0:0/96), the form the
// flows table stores.
func Convert(r io.Reader) (prefixes, names []byte, ranges int, err error) {
	var pb, nb bytes.Buffer
	pw, nw := csv.NewWriter(&pb), csv.NewWriter(&nb)
	pb.WriteString(prefixesHeader)
	nb.WriteString(namesHeader)
	seen := map[uint64]bool{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) < 5 {
			continue
		}
		as, err := strconv.ParseUint(f[2], 10, 32)
		if err != nil || as == 0 { // 0: not routed
			continue
		}
		from, err1 := netip.ParseAddr(f[0])
		to, err2 := netip.ParseAddr(f[1])
		if err1 != nil || err2 != nil || from.Is4() != to.Is4() || to.Less(from) {
			continue
		}
		asText := strconv.FormatUint(as, 10)
		for _, p := range rangePrefixes(from, to) {
			if err := pw.Write([]string{p, asText}); err != nil {
				return nil, nil, 0, err
			}
		}
		ranges++
		if !seen[as] {
			seen[as] = true
			if err := nw.Write([]string{asText, asName(f[4])}); err != nil {
				return nil, nil, 0, err
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, 0, err
	}
	pw.Flush()
	nw.Flush()
	return pb.Bytes(), nb.Bytes(), ranges, nil
}

// asName shortens "GOOGLE - Google LLC" to "Google LLC"; a description
// without the handle stays as it is.
func asName(desc string) string {
	desc = strings.TrimSpace(desc)
	if i := strings.Index(desc, " - "); i > 0 && i+3 < len(desc) {
		desc = strings.TrimSpace(desc[i+3:])
	}
	return desc
}

// rangePrefixes splits from..to (inclusive, same family) into the fewest
// CIDR prefixes, written as IPv6 (IPv4 mapped).
func rangePrefixes(from, to netip.Addr) []string {
	off := 0
	if from.Is4() {
		off = 96
		from, to = netip.AddrFrom16(from.As16()), netip.AddrFrom16(to.As16())
	}
	lo, hi := addrInt(from), addrInt(to)
	one := big.NewInt(1)
	var out []string
	for lo.Cmp(hi) <= 0 {
		// the largest block starting at lo that is aligned and fits
		size := 128
		for size > off {
			n := size - 1
			block := new(big.Int).Lsh(one, uint(128-n))
			if new(big.Int).Mod(lo, block).Sign() != 0 {
				break
			}
			end := new(big.Int).Add(lo, block)
			end.Sub(end, one)
			if end.Cmp(hi) > 0 {
				break
			}
			size = n
		}
		out = append(out, netip.PrefixFrom(intAddr(lo), size).String())
		lo.Add(lo, new(big.Int).Lsh(one, uint(128-size)))
	}
	return out
}

func addrInt(a netip.Addr) *big.Int {
	b := a.As16()
	return new(big.Int).SetBytes(b[:])
}

func intAddr(i *big.Int) netip.Addr {
	var b [16]byte
	i.FillBytes(b[:])
	return netip.AddrFrom16(b)
}
