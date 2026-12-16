package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

func newDBImportCmd(g *globals) *cobra.Command {
	var (
		f   targetFlags
		yes bool
	)
	cmd := &cobra.Command{
		Use:   "import <file>",
		Short: "Load a dump into the database, replacing what it holds",
		Long: `Upload a dump and load it into a database service made from a template,
replacing everything it holds:

  Postgres         pg_dump plain SQL or custom format (-Fc)
  MySQL, MariaDB   mysqldump SQL (--databases, not --all-databases)
  MongoDB          mongodump --archive (with or without --gzip)
  Redis, Valkey    an RDB file (dump.rdb)
  libSQL           SQLite SQL (sqlite3 app.db .dump, or a libSQL dump)

Any of them may be gzipped. A snapshot of the database's
volume is taken first: restore it in place to undo the import
(dock volume snapshot restore <id> --in-place). Postgres loads in one
transaction, so a failure changes nothing, and leaves out the dump's
owners and grants; libSQL loads in one transaction too. MySQL and MongoDB load into the running server;
Redis and Valkey stop while the file is written into their volume.

The file streams to the database as it is read; Ctrl-C cancels the
import. In a locked environment the upload waits as an access request.`,
		Example: `  dock db import shop.dump -s db
  dock db import backup.sql.gz -s mysql -e staging --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, t, err := g.open(f, needService)
			if err != nil {
				return err
			}
			file, err := os.Open(args[0])
			if err != nil {
				return err
			}
			defer func() { _ = file.Close() }()
			st, err := file.Stat()
			if err != nil {
				return err
			}
			name := filepath.Base(args[0])
			if !yes {
				q := fmt.Sprintf("Import %s (%s) into %s? It replaces everything %s holds, after a snapshot of what it holds now.", name, bytesize(st.Size()), t, t.Service)
				if err := g.io.Confirm(q, "yes"); err != nil {
					return err
				}
			}
			body := &progressReader{r: file, g: g, size: st.Size()}
			req, err := s.api.NewRequest(cmd.Context(), http.MethodPost, t.servicePath()+"/import?file="+url.QueryEscape(name), body)
			if err != nil {
				return err
			}
			req.ContentLength = st.Size()
			req.Header.Set("Content-Type", "application/octet-stream")
			req.Header.Set("Expect", "100-continue")
			g.io.Progressf("Uploading %s to %s", name, t)
			resp, err := s.api.Do(req)
			if err != nil {
				return err
			}
			defer func() { _ = resp.Body.Close() }()
			var res apitypes.DumpImport
			if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
				return fmt.Errorf("decode the server's answer: %w", err)
			}
			return g.io.Print(res, func() error {
				g.io.Successf("Imported %s into %s: %s in %s", res.File, t, bytesize(res.DumpBytes), (time.Duration(res.TookMs) * time.Millisecond).Round(time.Second))
				flags := t.flags()
				if g.org != "" {
					flags += " --org " + g.org
				}
				g.io.Detail(fmt.Sprintf("Snapshot %d holds what it held before: dock volume snapshot restore %d --in-place %s", res.SafetySnapshot, res.SafetySnapshot, flags))
				return nil
			})
		},
	}
	f.add(cmd, needService)
	cmd.Flags().BoolVar(&yes, "yes", false, "don't ask before replacing the database's data")
	return cmd
}

// progressReader prints how much of the file went, every 5 seconds
// while it is read. The server reads the upload as fast as the database
// loads it, so this is the import's progress.
type progressReader struct {
	r    io.Reader
	g    *globals
	size int64
	n    int64
	last time.Time
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	if p.last.IsZero() {
		p.last = time.Now()
	} else if time.Since(p.last) >= 5*time.Second && p.size > 0 {
		p.last = time.Now()
		p.g.io.Progressf("Imported %s of %s (%d%%)", bytesize(p.n), bytesize(p.size), p.n*100/p.size)
	}
	return n, err
}
