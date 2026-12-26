package mysql

// Checking a password against mysql.user's authentication_string, for the
// one case a login cannot be tried (judgeCapturedLogin). Nothing here is
// sent to the server or logged.

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"strconv"
	"strings"
)

// storedPasswordMatches reports whether password is the one stored for an
// account of plugin. known is false for a plugin or a form it cannot read.
func storedPasswordMatches(plugin string, stored []byte, password string) (match, known bool) {
	switch plugin {
	case "mysql_native_password":
		first := sha1.Sum([]byte(password))
		second := sha1.Sum(first[:])
		want := "*" + strings.ToUpper(hex.EncodeToString(second[:]))
		return subtle.ConstantTimeCompare([]byte(want), bytes.ToUpper(stored)) == 1, true
	case "sha256_password":
		// $5$<20 bytes salt>$<43 characters>, the same digest at SHA-256
		// crypt's own default rounds.
		const saltLen, hashLen, rounds = 20, 43, 5000
		const head = len("$5$")
		if len(stored) != head+saltLen+1+hashLen || string(stored[:head]) != "$5$" || stored[head+saltLen] != '$' {
			return false, false
		}
		got := sha256Crypt([]byte(password), stored[head:head+saltLen], rounds)
		return subtle.ConstantTimeCompare([]byte(got), stored[head+saltLen+1:]) == 1, true
	case "caching_sha2_password":
		// $A$<rounds/1000 in hex, 3 digits>$<20 bytes salt><43 characters>
		const saltLen, hashLen = 20, 43
		const head = len("$A$005$")
		if len(stored) != head+saltLen+hashLen || string(stored[:3]) != "$A$" || stored[head-1] != '$' {
			return false, false
		}
		thousands, err := strconv.ParseUint(string(stored[3:head-1]), 16, 16)
		if err != nil || thousands == 0 {
			return false, false
		}
		got := sha256Crypt([]byte(password), stored[head:head+saltLen], int(thousands)*1000)
		return subtle.ConstantTimeCompare([]byte(got), stored[head+saltLen:]) == 1, true
	}
	return false, false
}

// sha256Crypt is the digest of SHA-256 crypt (Drepper's specification),
// with the salt's whole length: MySQL's is 20 bytes.
func sha256Crypt(password, salt []byte, rounds int) string {
	sum := func(parts ...[]byte) []byte {
		h := sha256.New()
		for _, p := range parts {
			h.Write(p)
		}
		return h.Sum(nil)
	}
	// stretch is digest repeated to n bytes.
	stretch := func(digest []byte, n int) []byte {
		out := make([]byte, 0, n+len(digest))
		for len(out) < n {
			out = append(out, digest...)
		}
		return out[:n]
	}
	b := sum(password, salt, password)
	a := sha256.New()
	a.Write(password)
	a.Write(salt)
	a.Write(stretch(b, len(password)))
	for n := len(password); n > 0; n >>= 1 {
		if n&1 != 0 {
			a.Write(b)
		} else {
			a.Write(password)
		}
	}
	c := a.Sum(nil)
	p := stretch(sum(bytes.Repeat(password, len(password))), len(password))
	s := stretch(sum(bytes.Repeat(salt, 16+int(c[0]))), len(salt))
	for r := range rounds {
		var parts [][]byte
		if r&1 != 0 {
			parts = append(parts, p)
		} else {
			parts = append(parts, c)
		}
		if r%3 != 0 {
			parts = append(parts, s)
		}
		if r%7 != 0 {
			parts = append(parts, p)
		}
		if r&1 != 0 {
			parts = append(parts, c)
		} else {
			parts = append(parts, p)
		}
		c = sum(parts...)
	}
	const alphabet = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	var out strings.Builder
	write := func(hi, mid, lo byte, n int) {
		w := uint32(hi)<<16 | uint32(mid)<<8 | uint32(lo)
		for range n {
			out.WriteByte(alphabet[w&63])
			w >>= 6
		}
	}
	for i := range 10 {
		// The three bytes of group i rotate through the digest.
		x := [3]int{i, i + 10, i + 20}
		k := (3 - i%3) % 3
		write(c[x[k]], c[x[(k+1)%3]], c[x[(k+2)%3]], 4)
	}
	write(0, c[31], c[30], 3)
	return out.String()
}
