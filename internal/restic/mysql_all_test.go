package restic

import (
	"os/exec"
	"strings"
	"testing"
)

// A database that a lock keeps from being measured is dumped all the same.
// One that can't be dumped, or whose name no file can have, is named, and
// the ones after it are dumped.
func TestSharedMySQLBackupGoesOnPastAHang(t *testing.T) {
	out, _ := runAll(t, mysqlAllDump, map[string]string{
		"mysql":     `case "$*" in *"= 'docs'"*) sleep 60 ;; *DATA_LENGTH*) echo 1024 ;; *) printf 'blog\nmy shop.old\ndocs\nsys\n' ;; esac`,
		"mysqldump": `case "$*" in *"--databases blog") sleep 60 ;; *) echo "DUMP $*" >&2 ;; esac`,
	})
	if got := Named(out, NotBackedUp); got != "blog, my?shop.old" || !strings.Contains(out, `gave up on "blog"`) || strings.Count(out, "DUMP ") != 1 || !strings.Contains(out, "--databases docs") {
		t.Errorf("not backed up: %q\n%s", got, out)
	}
}

// Each dump loads as a login of its own, which can't be used afterwards,
// also when the load failed.
func TestSharedMySQLRestoreLocksItsLogins(t *testing.T) {
	out, sql := runAll(t, mysqlTools+mysqlAllLoad, map[string]string{
		"restic":    `printf 'blog\nmy_app\nlost\n' > $D/databases; echo 'one' > $D/blog.sql; echo 'two' > $D/my_app.sql`,
		"mysqldump": ``,
		"mysql": `case "$*" in
*--binary-mode*) read -r line; echo "$line by $*" >> $SQL; [ "$line" != one ] ;;
*) echo "args $*" >> $SQL; cat >> $SQL ;;
esac`,
	})
	if got := Named(out, NotRestored); got != "blog, lost" {
		t.Errorf("not restored: %q\n%s", got, out)
	}
	noPasswordInArgs(t, sql)
	for _, want := range []string{
		"GRANT ALL PRIVILEGES ON `my\\_app`.* TO 'dock_restored_2'@'%'",
		"-u dock_restored_2 --binary-mode",
		"'dock_restored_1'@'%' ACCOUNT LOCK", "'dock_restored_2'@'%' ACCOUNT LOCK",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("no %q in\n%s", want, sql)
		}
	}
}

func TestMySQLDefiners(t *testing.T) {
	for line, want := range map[string]string{
		"CREATE DEFINER=`shop_1`@`%` PROCEDURE `wipe`()":                         "CREATE PROCEDURE `wipe`()",
		`CREATE DEFINER="shop_1"@"%" FUNCTION "most"() RETURNS int`:              `CREATE FUNCTION "most"() RETURNS int`,
		`/*!50003 CREATE*/ /*!50017 DEFINER="a""b"@"%"*/ /*!50003 TRIGGER t "@"`: `/*!50003 CREATE*/ /*!50017 */ /*!50003 TRIGGER t "@"`,
		"/*!50003 CREATE*/ /*!50017 DEFINER=`a``b`@`%`*/ /*!50003 TRIGGER t":     "/*!50003 CREATE*/ /*!50017 */ /*!50003 TRIGGER t",
		"/*!50106 CREATE*/ /*!50117 DEFINER=`a`@`%`*/ /*!50106 EVENT e":          "/*!50106 CREATE*/ /*!50117 */ /*!50106 EVENT e",
		"/*!50013 DEFINER=`a`@`%` SQL SECURITY DEFINER */":                       "/*!50013 SQL SECURITY DEFINER */",
		"INSERT INTO `t` VALUES ('CREATE DEFINER=`a`@`%` stays');":               "INSERT INTO `t` VALUES ('CREATE DEFINER=`a`@`%` stays');",
	} {
		cmd := exec.Command("sed", "-E", mysqlDefiners)
		cmd.Stdin = strings.NewReader(line)
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != want {
			t.Errorf("%s\nbecame %s (%v)", line, out, err)
		}
	}
}
