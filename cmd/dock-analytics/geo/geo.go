// Package geo looks up where an address prefix is (ADR 0037): DB-IP's IP
// to City Lite database (CC BY 4.0: "IP Geolocation by DB-IP",
// https://db-ip.com), downloaded into the store's volume and replaced
// monthly. The ingest has already cut the address to its /24 (IPv6 /48);
// the store looks the prefix up and drops it.
package geo

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"

	"github.com/NordTempo/tempoDock/cmd/dock-analytics/store"
)

// Attribution is what the UI shows wherever locations appear, as the
// licence asks.
const Attribution = "IP Geolocation by DB-IP"

// The databases in the directory: DB-IP's IP to City Lite and IP to ASN
// Lite (the network an address is in, for the bot check, ADR 0116), with
// the month each is from in a file next to it.
const (
	fileName     = "dbip-city-lite.mmdb"
	monthFile    = "month"
	asnFileName  = "dbip-asn-lite.mmdb"
	asnMonthFile = "asn-month"
)

// DownloadURL and ASNDownloadURL are where a month's databases are, by
// year and month.
const (
	DownloadURL    = "https://download.db-ip.com/free/dbip-city-lite-%04d-%02d.mmdb.gz"
	ASNDownloadURL = "https://download.db-ip.com/free/dbip-asn-lite-%04d-%02d.mmdb.gz"
)

// maxDownload caps a download (the city database is about 130 MB).
const maxDownload = 1 << 30

// DB is the current databases; it is safe for concurrent use and may have
// none yet.
type DB struct {
	dir string
	// updating serializes Update, so two downloads don't race.
	updating sync.Mutex

	mu        sync.RWMutex
	city, asn dataset
}

// dataset is one of the databases: where it comes from, and the one
// there is.
type dataset struct {
	// url is DownloadURL or ASNDownloadURL; tests change it.
	url             string
	file, monthFile string
	reader          *maxminddb.Reader
	// month is the database's month, "2026-10"; "" for none.
	month string
}

// Open loads the databases in dir, those there are.
func Open(dir string) (*DB, error) {
	db := &DB{dir: dir,
		city: dataset{url: DownloadURL, file: fileName, monthFile: monthFile},
		asn:  dataset{url: ASNDownloadURL, file: asnFileName, monthFile: asnMonthFile},
	}
	var errs []error
	for _, d := range []*dataset{&db.city, &db.asn} {
		path := filepath.Join(dir, d.file)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		r, err := maxminddb.Open(path)
		if err != nil {
			errs = append(errs, fmt.Errorf("open %s: %w", path, err))
			continue
		}
		month, _ := os.ReadFile(filepath.Join(dir, d.monthFile))
		d.reader, d.month = r, string(month)
	}
	return db, errors.Join(errs...)
}

// Month is the city database's month, "" for none.
func (db *DB) Month() string {
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.city.month
}

// record is the part of a city record the store keeps.
type record struct {
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
	Subdivisions []struct {
		Names map[string]string `maxminddb:"names"`
	} `maxminddb:"subdivisions"`
	City struct {
		Names map[string]string `maxminddb:"names"`
	} `maxminddb:"city"`
	Location struct {
		Latitude  float64 `maxminddb:"latitude"`
		Longitude float64 `maxminddb:"longitude"`
	} `maxminddb:"location"`
}

// asnRecord is the part of an ASN record the store reads.
type asnRecord struct {
	ASN uint32 `maxminddb:"autonomous_system_number"`
}

// Locate implements store.Locator: the prefix's country (ISO code),
// region, city with its coordinates, and network, empty when unknown or without a database.
func (db *DB) Locate(prefix string) store.Location {
	a, err := netip.ParseAddr(prefix)
	if err != nil {
		return store.Location{}
	}
	db.mu.RLock()
	defer db.mu.RUnlock()
	var loc store.Location
	if db.city.reader != nil {
		var r record
		if err := db.city.reader.Lookup(a).Decode(&r); err == nil {
			loc = store.Location{Country: r.Country.ISOCode, City: r.City.Names["en"],
				Lat: r.Location.Latitude, Lon: r.Location.Longitude}
			if len(r.Subdivisions) > 0 {
				loc.Region = r.Subdivisions[0].Names["en"]
			}
		}
	}
	if db.asn.reader != nil {
		var r asnRecord
		if err := db.asn.reader.Lookup(a).Decode(&r); err == nil {
			loc.ASN = r.ASN
		}
	}
	return loc
}

// Cities finds the coordinates of the cities in want, named as Locate
// names them, for cities the store counted before it kept coordinates
// (store.FillCoordinates). It walks the city database once, reading only
// the country of records in a country not wanted, and stops when it has
// them all; those it doesn't find are left out. About a second and 16 MB
// for the whole database.
func (db *DB) Cities(ctx context.Context, want map[store.City]bool) (map[store.City][2]float64, error) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.city.reader == nil || len(want) == 0 {
		return nil, nil
	}
	countries := map[string]bool{}
	for c := range want {
		countries[c.Country] = true
	}
	found := map[store.City][2]float64{}
	// Many networks share a record: each is read once. Records are inside
	// the file, so a bit per byte of it covers their offsets (16 MB).
	st, err := os.Stat(filepath.Join(db.dir, db.city.file))
	if err != nil {
		return nil, err
	}
	seen := make([]uint64, st.Size()/64+1)
	n := 0
	for res := range db.city.reader.Networks() {
		if err := res.Err(); err != nil {
			return found, err
		}
		if n++; n%65536 == 0 && ctx.Err() != nil {
			return found, ctx.Err()
		}
		// An offset past the bitmap (the file at the path was replaced
		// since this reader opened it) is read, just not deduplicated.
		off := res.Offset()
		if w := off / 64; w < uintptr(len(seen)) {
			if seen[w]&(1<<(off%64)) != 0 {
				continue
			}
			seen[w] |= 1 << (off % 64)
		}
		var cc string
		if err := res.DecodePath(&cc, "country", "iso_code"); err != nil || !countries[cc] {
			continue
		}
		var r record
		if err := res.Decode(&r); err != nil {
			continue
		}
		c := store.City{Country: cc, City: r.City.Names["en"]}
		if len(r.Subdivisions) > 0 {
			c.Region = r.Subdivisions[0].Names["en"]
		}
		if !want[c] {
			continue
		}
		if _, ok := found[c]; !ok {
			found[c] = [2]float64{r.Location.Latitude, r.Location.Longitude}
			if len(found) == len(want) {
				break
			}
		}
	}
	return found, nil
}

// Update makes sure the databases are t's month's: it downloads each
// (falling back to the month before, which DB-IP serves until the new one
// is out) unless it has it already, and swaps it in. It reports the city
// database's month; a failed ASN download only shows in the error.
func (db *DB) Update(ctx context.Context, t time.Time) (string, error) {
	db.updating.Lock()
	defer db.updating.Unlock()
	if err := os.MkdirAll(db.dir, 0o700); err != nil {
		return db.Month(), err
	}
	cityErr := db.update(ctx, &db.city, t)
	asnErr := db.update(ctx, &db.asn, t)
	return db.Month(), errors.Join(cityErr, asnErr)
}

// update brings one database to t's month, or the month before.
func (db *DB) update(ctx context.Context, d *dataset, t time.Time) error {
	db.mu.RLock()
	have := d.month
	db.mu.RUnlock()
	if have == t.UTC().Format("2006-01") {
		return nil
	}
	var errs []error
	for _, m := range []time.Time{t.UTC(), t.UTC().AddDate(0, -1, 0)} {
		month := m.Format("2006-01")
		if month == have {
			return nil // last month's is what there is
		}
		err := db.download(ctx, d, fmt.Sprintf(d.url, m.Year(), int(m.Month())), month)
		if err == nil {
			return nil
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// download fetches url into the directory as month's database and swaps
// it in once it opens.
func (db *DB) download(ctx context.Context, d *dataset, url, month string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", url, resp.Status)
	}
	zr, err := gzip.NewReader(io.LimitReader(resp.Body, maxDownload))
	if err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	tmp, err := os.CreateTemp(db.dir, ".download-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := io.Copy(tmp, io.LimitReader(zr, maxDownload)); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("download %s: %w", url, err)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// The reader maps the file, so it stays valid across the rename; the
	// old one keeps its own file until it is closed after the swap.
	r, err := maxminddb.Open(tmp.Name())
	if err != nil {
		return fmt.Errorf("the download from %s isn't a database: %w", url, err)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(db.dir, d.file)); err != nil {
		_ = r.Close()
		return err
	}
	db.mu.Lock()
	old := d.reader
	d.reader, d.month = r, month
	db.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	return os.WriteFile(filepath.Join(db.dir, d.monthFile), []byte(month), 0o600)
}
