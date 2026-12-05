package ingest

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Salts are the daily salts visitor IDs are hashed with (ADR 0037). The
// control plane makes a random one per UTC day and hands each server
// today's and tomorrow's; a day's salt is deleted once the day is over,
// so nobody, Dock included, can recompute yesterday's visitor IDs. A
// yearly salt, made and deleted the same way per UTC year, hashes the
// person IDs of sites that remember visitors (ADR 0122). They are kept in
// a file (0600) so a server restarted while the control plane is
// unreachable still counts visitors.
type Salts struct {
	path  string
	mu    sync.RWMutex
	days  map[int64][]byte
	years map[int][]byte
}

// SaltBytes is the length of a salt.
const SaltBytes = 32

// Day is the UTC day number of t: days since 1970-01-01.
func Day(t time.Time) int64 { return t.Unix() / 86400 }

// OpenSalts reads the salts kept at path (none if it doesn't exist).
func OpenSalts(path string) (*Salts, error) {
	s := &Salts{path: path, days: map[int64][]byte{}, years: map[int][]byte{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var stored map[string][]byte
	if err := json.Unmarshal(b, &stored); err != nil {
		return nil, err
	}
	for k, v := range stored {
		if len(v) != SaltBytes {
			continue
		}
		if y, ok := strings.CutPrefix(k, "y"); ok {
			if n, err := strconv.Atoi(y); err == nil {
				s.years[n] = v
			}
		} else if d, err := strconv.ParseInt(k, 10, 64); err == nil {
			s.days[d] = v
		}
	}
	return s, nil
}

// Set replaces the salts with days (UTC day number to salt) and years
// (UTC year to salt), keeping only today's, this year's and later ones,
// and saves them.
func (s *Salts) Set(days map[int64][]byte, years map[int][]byte, now time.Time) error {
	today, year := Day(now), now.UTC().Year()
	keep := map[int64][]byte{}
	keepYears := map[int][]byte{}
	stored := map[string][]byte{}
	for d, v := range days {
		if d >= today && len(v) == SaltBytes {
			keep[d] = v
			stored[strconv.FormatInt(d, 10)] = v
		}
	}
	for y, v := range years {
		if y >= year && len(v) == SaltBytes {
			keepYears[y] = v
			stored["y"+strconv.Itoa(y)] = v
		}
	}
	if err := s.save(stored); err != nil {
		// The yearly salts may be ones the control plane just took away
		// (ADR 0122): stop making person IDs until a Set lands.
		s.dropYears()
		return err
	}
	s.mu.Lock()
	s.days, s.years = keep, keepYears
	s.mu.Unlock()
	return nil
}

// save writes stored to the salts file, when there is one.
func (s *Salts) save(stored map[string][]byte) error {
	b, err := json.Marshal(stored)
	if err != nil || s.path == "" {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// dropYears forgets the yearly salts in memory, so no event gets a
// person ID until the next Set: for salts that couldn't be saved, which
// may be ones the control plane just took away (ADR 0122).
func (s *Salts) dropYears() {
	s.mu.Lock()
	s.years = nil
	s.mu.Unlock()
}

// get returns day's salt.
func (s *Salts) get(day int64) ([]byte, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.days[day]
	return v, ok
}

// year returns year's salt (a UTC year).
func (s *Salts) year(year int) ([]byte, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.years[year]
	return v, ok
}

// maxHashedAgent caps the user agent bytes that go into a visitor ID.
const maxHashedAgent = 400

// visitorID is hash(salt, site, IP, user agent): the same person on the
// same day and site, and nothing that names them.
func visitorID(salt []byte, site int64, ip, ua string) uint64 {
	var buf [SaltBytes + 8 + 46 + 1 + maxHashedAgent]byte
	n := copy(buf[:], salt)
	binary.BigEndian.PutUint64(buf[n:], uint64(site))
	n += 8
	n += copy(buf[n:n+46], ip)
	buf[n] = 0
	n++
	n += copy(buf[n:], ua[:min(len(ua), maxHashedAgent)])
	sum := sha256.Sum256(buf[:n])
	return binary.BigEndian.Uint64(sum[:8])
}
