package server

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"mini-redis/resp"
)

// worded exactly as Redis
var (
	errSyntax = resp.Error("ERR syntax error")
	errNotInt = resp.Error("ERR value is not an integer or out of range")
)

func errExpireTime(cmd string) resp.Reply {
	return resp.Error(fmt.Sprintf("ERR invalid expire time in '%s' command", strings.ToLower(cmd)))
}

// set handles SET k v [EX s | PX ms | EXAT t | PXAT t].
func (s *Server) set(args []string) resp.Reply {
	if len(args) < 3 {
		return wrongArgs(args[0])
	}
	var expireAt int64 // unix ms; 0 = none
	for i := 3; i < len(args); i++ {
		unit, absolute, ok := expireOption(args[i])
		// unknown option, second expiry, or no value after it
		if !ok || expireAt != 0 || i+1 == len(args) {
			return errSyntax
		}
		i++
		n, err := strconv.ParseInt(args[i], 10, 64)
		if err != nil {
			return errNotInt
		}
		if n <= 0 {
			return errExpireTime(args[0])
		}
		if expireAt, ok = s.toUnixMilli(n, unit, absolute); !ok {
			return errExpireTime(args[0])
		}
	}

	if expireAt == 0 {
		s.cache.Set(args[1], args[2])
	} else {
		s.cache.SetWithExpiry(args[1], args[2], time.UnixMilli(expireAt))
	}
	return resp.SimpleString("OK")
}

// expireOption maps a SET option to ms per unit and absolute-or-relative.
func expireOption(opt string) (unit int64, absolute, ok bool) {
	switch strings.ToUpper(opt) {
	case "EX":
		return 1000, false, true
	case "PX":
		return 1, false, true
	case "EXAT":
		return 1000, true, true
	case "PXAT":
		return 1, true, true
	}
	return 0, false, false
}

// toUnixMilli turns n units into an absolute unix ms time.
// false on int64 overflow: Redis rejects those too.
func (s *Server) toUnixMilli(n, unit int64, absolute bool) (int64, bool) {
	if n > math.MaxInt64/unit {
		return 0, false
	}
	ms := n * unit
	if absolute {
		return ms, true
	}
	now := s.cache.Now().UnixMilli()
	if ms > math.MaxInt64-now {
		return 0, false
	}
	return now + ms, true
}

// expire handles EXPIRE (unit 1000) and PEXPIRE (unit 1).
func (s *Server) expire(args []string, unit int64) resp.Reply {
	if len(args) != 3 {
		return wrongArgs(args[0])
	}
	n, err := strconv.ParseInt(args[2], 10, 64)
	if err != nil {
		return errNotInt
	}
	// non-positive: already expired, delete now
	if n <= 0 {
		return boolReply(s.cache.Del(args[1]))
	}
	at, ok := s.toUnixMilli(n, unit, false)
	if !ok {
		return errExpireTime(args[0])
	}
	return boolReply(s.cache.Expire(args[1], time.UnixMilli(at)))
}

// ttl handles TTL and PTTL: -2 no key, -1 no expiry.
func (s *Server) ttl(args []string, inMillis bool) resp.Reply {
	if len(args) != 2 {
		return wrongArgs(args[0])
	}
	at, exists := s.cache.ExpireTime(args[1])
	if !exists {
		return resp.Integer(-2)
	}
	if at.IsZero() {
		return resp.Integer(-1)
	}
	// clock may tick between the two reads: clamp, as Redis
	ms := max(at.UnixMilli()-s.cache.Now().UnixMilli(), 0)
	if inMillis {
		return resp.Integer(ms)
	}
	return resp.Integer((ms + 500) / 1000) // nearest second, as Redis
}

func boolReply(b bool) resp.Reply {
	if b {
		return resp.Integer(1)
	}
	return resp.Integer(0)
}
