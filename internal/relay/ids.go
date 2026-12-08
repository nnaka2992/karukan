package relay

import (
	"bytes"
	"encoding/json"
	"math/big"
	"strconv"
	"strings"
)

// idKey is raw, an id from a valid JSON value, spelled one way, to match
// a request with its response: the server may spell the id otherwise than
// the client did, such as a letter the client escaped (é) as itself,
// or 1.0 as 1. Numbers keep every digit: no two ids of different values
// have the same key, however large.
func idKey(raw json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	_ = dec.Decode(&v) // raw is valid JSON
	if n, ok := v.(json.Number); ok {
		return numberKey(string(n))
	}
	key, _ := json.Marshal(v) // never fails: v was read from JSON
	return string(key)
}

// numberKey is s, a JSON number, written one way for its value: its
// significant digits and the power of ten they are multiplied by, so 1200,
// 1.2e3 and 12.00e2 are all 12e2; zero is 0.
func numberKey(s string) string {
	sign, significant, exponent := decimal(s)
	if significant == "" {
		return "0"
	}
	return sign + significant + "e" + exponent.String()
}

// decimal is s, a JSON number: its sign ("" or "-"), its significant
// digits ("" for zero), and the power of ten they are multiplied by.
func decimal(s string) (string, string, *big.Int) {
	sign := ""
	if s[0] == '-' {
		sign, s = "-", s[1:]
	}
	mantissa, exponent, found := strings.Cut(strings.ToLower(s), "e")
	if !found {
		exponent = "0"
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	significant := strings.TrimRight(digits, "0")
	// A JSON number's exponent is digits after an optional sign.
	power, _ := new(big.Int).SetString(exponent, 10)
	power.Add(power, big.NewInt(int64(len(digits)-len(significant)-len(fraction))))
	return sign, significant, power
}

// maxSafeInteger is the largest integer that JavaScript, and so a header
// argument (x-mcp-header), holds exactly: 2^53-1.
const maxSafeInteger = 1<<53 - 1

// integerText is s, a JSON number, as decimal digits when its value is a
// whole number within maxSafeInteger of zero.
func integerText(s string) (string, bool) {
	sign, significant, power := decimal(s)
	if significant == "" {
		return "0", true
	}
	// 10^15 is the highest power of ten in maxSafeInteger: past it, a
	// number is too large, and its digits are not written out.
	if power.Sign() < 0 || power.Cmp(big.NewInt(15)) > 0 {
		return "", false
	}
	text := significant + strings.Repeat("0", int(power.Int64()))
	if n, err := strconv.ParseInt(text, 10, 64); err != nil || n > maxSafeInteger {
		return "", false
	}
	return sign + text, true
}
