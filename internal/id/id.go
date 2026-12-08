// Package id reads and makes the UUIDs that name karukan's records.
package id

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// Parse reads a UUID in its 36-character form (8-4-4-4-12 hexadecimal
// digits, in either case), as RFC 9562 writes it. Any version is a UUID.
func Parse(s string) (pgtype.UUID, bool) {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return pgtype.UUID{}, false
	}
	var u pgtype.UUID
	digits := s[0:8] + s[9:13] + s[14:18] + s[19:23] + s[24:36]
	if _, err := hex.Decode(u.Bytes[:], []byte(digits)); err != nil {
		return pgtype.UUID{}, false
	}
	u.Valid = true
	return u, true
}

// IsV7 says whether u is a UUID version 7 (RFC 9562): version 7, variant
// 10.
func IsV7(u pgtype.UUID) bool {
	return u.Bytes[6]>>4 == 7 && u.Bytes[8]>>6 == 2
}

// Time is the time a UUID version 7 carries: its first 48 bits, Unix time in
// milliseconds.
func Time(u pgtype.UUID) time.Time {
	var ms [8]byte
	copy(ms[2:], u.Bytes[:6])
	return time.UnixMilli(int64(binary.BigEndian.Uint64(ms[:])))
}

// V7 makes a UUID version 7 that carries t (to the millisecond), the rest
// random, as PostgreSQL's uuidv7() does. The tests make ids and keys with it.
func V7(t time.Time) pgtype.UUID {
	u := pgtype.UUID{Valid: true}
	_, _ = rand.Read(u.Bytes[:]) // crypto/rand.Read never fails
	var ms [8]byte
	binary.BigEndian.PutUint64(ms[:], uint64(t.UnixMilli()))
	copy(u.Bytes[:6], ms[2:])
	u.Bytes[6] = 0x70 | u.Bytes[6]&0x0f
	u.Bytes[8] = 0x80 | u.Bytes[8]&0x3f
	return u
}
