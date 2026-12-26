package restic

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NordTempo/tempoDock/internal/apitypes"
)

// A ClickHouse backup stores the files the server's BACKUP wrote into its
// volume, and removes them whether restic took them or failed: left
// behind, each would hold a copy of the data on the database's disk.
//
// The real script runs under /bin/sh with stub binaries:
// `clickhouse-client` writes a backup into the folder its query names,
// `restic` lists what it was asked to back up, or fails.
func TestClickHouseBackupLeavesNoCopy(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	for _, resticFails := range []bool{false, true} {
		dir := t.TempDir()
		bin, vol := filepath.Join(dir, "bin"), filepath.Join(dir, "backups")
		for _, d := range []string{bin, vol} {
			if err := os.Mkdir(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		stub := func(name, body string) {
			if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		stub("clickhouse-client", `case "$*" in *"TO File('dock/')"*) mkdir -p `+vol+`/dock/data/app && echo x > `+vol+`/dock/data/app/t.bin ;; esac
`)
		backup := `find . -type f > ` + dir + `/stored
  echo '{"message_type":"summary","snapshot_id":"0123456789abcdef","total_bytes_processed":1}'`
		if resticFails {
			backup = `exit 1`
		}
		stub("restic", `case "$1" in
cat) exit 0 ;;
backup) `+backup+` ;;
snapshots) echo '[]' ;;
esac
`)
		script, err := BackupScript(apitypes.BackupClickHouse)
		if err != nil {
			t.Fatal(err)
		}
		script = strings.ReplaceAll(script, BinDir+"/restic --quiet", filepath.Join(bin, "restic"))
		script = strings.ReplaceAll(script, ClickHouseBackups, vol)
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = []string{
			"PATH=" + bin + ":/usr/bin:/bin", "CLICKHOUSE_HOST=db", "CLICKHOUSE_USER=default", "CLICKHOUSE_PASSWORD=pw",
			"RESTIC_REPOSITORY=" + dir, "RESTIC_PASSWORD=p",
			"DOCK_TAG=dock-s7", "DOCK_KEEP_DAILY=7", "DOCK_KEEP_WEEKLY=4", "DOCK_KEEP_MONTHLY=6",
		}
		out, err := cmd.CombinedOutput()
		if (err != nil) != resticFails {
			t.Fatalf("restic fails %t: the job: %v\n%s", resticFails, err, out)
		}
		if !resticFails {
			if stored, _ := os.ReadFile(filepath.Join(dir, "stored")); string(stored) != "./data/app/t.bin\n" {
				t.Errorf("restic stored %q, want the backup's files from its root", stored)
			}
		}
		if _, err := os.Stat(filepath.Join(vol, "dock")); !os.IsNotExist(err) {
			t.Errorf("restic fails %t: the backup's files are left in the volume: %v", resticFails, err)
		}
	}
}
