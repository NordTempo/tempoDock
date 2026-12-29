package datapanel

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/data"
)

// Changesets (ADR 0016 section 5): row changes previewed, stored as
// pending, then committed in one transaction (by their author with level
// write, or approved by someone with Approve) or rejected. Pending ones
// expire after apitypes.DataChangesetExpiry; nothing runs on a timer, they
// are expired lazily (Host.ExpireChangesets) before they are read.

type decisions struct {
	mu  sync.Mutex
	ids map[int64]bool
}

func (d *decisions) claim(id int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ids[id] {
		return false
	}
	if d.ids == nil {
		d.ids = map[int64]bool{}
	}
	d.ids[id] = true
	return true
}

func (d *decisions) done(id int64) {
	d.mu.Lock()
	delete(d.ids, id)
	d.mu.Unlock()
}

func (p *Panel[D]) changesetFor(ctx context.Context, a Actor, tg *target[D], cs Changeset) apitypes.DataChangeset {
	expires := cs.ExpiresAt
	out := apitypes.DataChangeset{
		ID: cs.ID, Status: cs.Status, Author: cs.Author, AuthorKind: cs.AuthorKind,
		Message: cs.Message, Changes: cs.Changes, KeyChanges: cs.KeyChanges, SQL: cs.SQL, RowsAffected: cs.RowsAffected, Conflicts: cs.Conflicts,
		ConfirmCommit: tg.db.Perm.ConfirmCommit, CreatedAt: cs.CreatedAt, ExpiresAt: &expires,
		DecidedAt: cs.DecidedAt, DecidedBy: cs.DecidedBy, Reason: cs.Reason,
	}
	if tg.db.Perm.Sensitive == apitypes.SensitiveVisible {
		return out
	}
	if len(tg.sensitive) > 0 {
		out.Conflicts = slices.Clone(out.Conflicts)
		for i, cf := range out.Conflicts {
			out.Conflicts[i].Message = maskRefusal(tg.db.Engine, cf)
		}
		if changes, conflicts, touched := maskChanges(out.Changes, out.Conflicts, p.hides(ctx, a, tg)); touched {
			out.Changes, out.Conflicts, out.SQL = changes, conflicts, p.redact(tg.db.Engine, out.SQL)
			if _, ok := tg.eng.(data.MasksItself); ok {

				out.SQL = redactedText
			}
		}
	}
	if keys, conflicts, touched := maskKeyChanges(out.KeyChanges, out.Conflicts, tg.sensitiveKeys); touched {
		out.KeyChanges, out.Conflicts, out.SQL = keys, conflicts, redactedText
	}
	return out
}

// refusals are the messages of MySQL, MariaDB and PostgreSQL that a masked
// caller may read. Their groups leave out the values they quote.
var refusals = regexp.MustCompile(`(?s)^(?:` + strings.Join([]string{
	`(Duplicate entry) '.*'( for key '[^']*')`,
	"(Incorrect [a-zA-Z]+ value): '.*'( for column (?:'[^']*'|`[^`]*`\\.`[^`]*`\\.`[^`]*`) at row \\d+)",
	`((?:Data too long|Data truncated|Out of range value) for column '[^']*' at row \d+)`,
	`(Column '[^']*' cannot be null)`,
	`(Field '[^']*' doesn't have a default value)`,
	`(Check constraint '[^']*' is violated\.)`,
	"(CONSTRAINT `[^`]*` failed for `[^`]*`\\.`[^`]*`)",
	"(Cannot (?:add or update a child|delete or update a parent) row: a foreign key constraint fails(?: \\((?:`[^`]*`|[A-Z .,()])*\\))?)",
	`((?:Lock wait timeout exceeded|Deadlock found when trying to get lock); try restarting transaction)`,

	`(null value in column "[^"]*" of relation "[^"]*" violates not-null constraint)`,
	`(new row for relation "[^"]*" violates (?:check constraint "[^"]*"|partition constraint))`,
	`(duplicate key value violates unique constraint "[^"]*")`,
	`(conflicting key value violates exclusion constraint "[^"]*")`,
	`((?:insert or update|update or delete) on table "[^"]*" violates foreign key constraint "[^"]*"(?: on table "[^"]*")?)`,
	`(invalid input syntax for type [a-z ]+): ".*"`,
	`(value too long for type [a-z ]+\(\d+\))`,
	`(canceling statement due to (?:lock|statement) timeout|deadlock detected)`,
}, "|") + `)$`)

func maskRefusal(engine apitypes.DataEngine, cf apitypes.DataConflict) string {
	quotes := engine == apitypes.EngineMySQL || engine == apitypes.EnginePostgres
	if cf.Reason != apitypes.ConflictFailed || !quotes {
		return cf.Message
	}
	if m := refusals.FindStringSubmatch(cf.Message); m != nil {
		return strings.Join(m[1:], "")
	}
	return "the database refused it; its message is masked for you, as it can quote a value"
}

func maskKeyChanges(changes []apitypes.DataKeyChange, conflicts []apitypes.DataConflict, patterns []string) ([]apitypes.DataKeyChange, []apitypes.DataConflict, bool) {
	touched := false
	for i, ch := range changes {
		pattern, ok := data.KeySensitive(patterns, ch.Key)
		if !ok {
			continue
		}
		if !touched {
			touched = true
			changes, conflicts = slices.Clone(changes), slices.Clone(conflicts)
		}
		changes[i] = apitypes.DataKeyChange{Op: ch.Op, DB: ch.DB, Key: pattern}
		for j, cf := range conflicts {
			if cf.Change == i {
				conflicts[j].Current = nil
			}
		}
	}
	for j, cf := range conflicts {
		if touched && (cf.Reason == apitypes.ConflictFailed || cf.Reason == apitypes.ConflictPartly) {
			code, _, _ := strings.Cut(cf.Message, " ")
			conflicts[j].Message = "Redis answered " + code + "; the rest is masked for you"
		}
	}
	return changes, conflicts, touched
}

func checkSensitiveKeyChanges[D any](tg *target[D], changes []apitypes.DataKeyChange) error {
	if tg.db.Perm.Sensitive == apitypes.SensitiveVisible {
		return nil
	}
	for _, ch := range changes {
		if pattern, ok := data.KeySensitive(tg.sensitiveKeys, ch.Key); ok {
			return forbidden("keys matching %s are sensitive and masked for you; leave them out of the changes", pattern)
		}
	}
	return nil
}

func summarizeKeyChanges(changes []apitypes.DataKeyChange) string {
	noun := "changes"
	if len(changes) == 1 {
		noun = "change"
	}
	db := 0
	if len(changes) > 0 {
		db = changes[0].DB
	}
	return fmt.Sprintf("%d %s to keys in db %d", len(changes), noun, db)
}

// marksArePaths reports whether a sensitive mark covers the fields inside
// the one it names. Elsewhere a dot is part of a column's own name.
func marksArePaths(e apitypes.DataEngine) bool { return e == apitypes.EngineMongoDB }

func touches(ch apitypes.DataChange, col apitypes.DataColumnRef, paths bool) bool {
	if ch.Table != col.Schema+"."+col.Table {
		return false
	}
	return hasOverlap(ch.Key, col.Column, paths) || hasOverlap(ch.Old, col.Column, paths) || hasOverlap(ch.New, col.Column, paths)
}

func overlaps(field, col string, paths bool) bool {
	return field == col || paths && (strings.HasPrefix(col, field+".") || strings.HasPrefix(field, col+"."))
}

func hasOverlap[V any](m map[string]V, col string, paths bool) bool {
	for k := range m {
		if overlaps(k, col, paths) {
			return true
		}
	}
	return false
}

// hides returns what tells the columns of a stored change that the caller
// sees masked. Where marks aren't paths it needs the schema, for the
// computed columns and the tables that share rows with a marked one: a
// column the schema lacks is masked, and so is every one when the schema
// can't be read.
func (p *Panel[D]) hides(ctx context.Context, a Actor, tg *target[D]) func(table, column string) bool {
	if marksArePaths(tg.db.Engine) {
		return func(table, column string) bool {
			return slices.ContainsFunc(tg.sensitive, func(m apitypes.DataColumnRef) bool {
				return table == m.Schema+"."+m.Table && overlaps(column, m.Column, true)
			})
		}
	}
	shown := map[string]map[string]bool{}
	if t, ok := tg.eng.(data.Tables); ok && tg.t.Dial != nil {
		s, err := t.Schema(ctx, tg.t, tg.call(a, false), tg.sensitive)
		if err != nil {
			p.log.Warn("read the schema to mask a changeset", "database", tg.db.Name, "err", err)
		}
		for _, tb := range s.Tables {
			marked := slices.ContainsFunc(tb.Columns, func(c apitypes.DataColumn) bool { return c.Sensitive })
			cols := map[string]bool{}
			for _, c := range tb.Columns {
				cols[c.Name] = !c.Sensitive && (!marked || !c.Computed())
			}
			shown[tb.Schema+"."+tb.Name] = cols
		}
	}
	return func(table, column string) bool { return !shown[table][column] }
}

func maskChanges(changes []apitypes.DataChange, conflicts []apitypes.DataConflict, hides func(table, column string) bool) ([]apitypes.DataChange, []apitypes.DataConflict, bool) {
	changes, conflicts = slices.Clone(changes), slices.Clone(conflicts)
	touched := false
	for i, ch := range changes {
		hide := func(column string) bool { return hides(ch.Table, column) }
		key, inKey := without(ch.Key, hide)
		old, inOld := without(ch.Old, hide)
		now, inNew := without(ch.New, hide)
		ch.Key, ch.Old, ch.New = key, old, now
		changes[i] = ch
		touched = touched || inKey || inOld || inNew
		for j, cf := range conflicts {
			if cf.Change == i {
				current, inCurrent := without(cf.Current, hide)
				conflicts[j].Current = current
				touched = touched || inCurrent
			}
		}
	}
	return changes, conflicts, touched
}

func without[V any](m map[string]V, hide func(column string) bool) (map[string]V, bool) {
	out := maps.Clone(m)
	maps.DeleteFunc(out, func(k string, _ V) bool { return hide(k) })
	return out, len(out) != len(m)
}

func isAuthor(a Actor, cs Changeset) bool {
	switch {
	case a.UserID != 0:
		return cs.UserID == a.UserID
	case a.TokenID != 0:
		return cs.TokenID == a.TokenID
	}
	return false
}

func (p *Panel[D]) checkSensitiveChanges(ctx context.Context, a Actor, tg *target[D], changes []apitypes.DataChange) error {
	if tg.db.Perm.Sensitive == apitypes.SensitiveVisible || len(tg.sensitive) == 0 {
		return nil
	}
	hidden, err := p.withComputed(ctx, a, tg)
	if err != nil {
		return err
	}
	paths := marksArePaths(tg.db.Engine)
	for _, ch := range changes {
		for _, col := range hidden {
			if touches(ch, col, paths) {
				return forbidden("%s.%s is sensitive and masked for you; leave it out of the changes", ch.Table, col.Column)
			}
		}
	}
	return nil
}

// withComputed is the sensitive columns, those of the tables that share
// rows with theirs and, in all these, the computed ones, whose value in a
// conflict would tell a sensitive one's.
func (p *Panel[D]) withComputed(ctx context.Context, a Actor, tg *target[D]) ([]apitypes.DataColumnRef, error) {
	t, ok := tg.eng.(data.Tables)
	if !ok {
		return tg.sensitive, nil
	}
	s, err := t.Schema(ctx, tg.t, tg.call(a, false), tg.sensitive)
	if err != nil {
		return nil, p.dataError(tg.db, err)
	}
	out := slices.Clone(tg.sensitive)
	for _, tb := range s.Tables {
		if !slices.ContainsFunc(tb.Columns, func(c apitypes.DataColumn) bool { return c.Sensitive }) {
			continue
		}
		for _, col := range tb.Columns {
			if col.Sensitive || col.Computed() {
				out = append(out, apitypes.DataColumnRef{Schema: tb.Schema, Table: tb.Name, Column: col.Name})
			}
		}
	}
	return out, nil
}

func summarizeChanges(changes []apitypes.DataChange) string {
	var tables []string
	for _, ch := range changes {
		if !slices.Contains(tables, ch.Table) {
			tables = append(tables, ch.Table)
		}
	}
	noun := "changes"
	if len(changes) == 1 {
		noun = "change"
	}
	return fmt.Sprintf("%d %s to %s", len(changes), noun, strings.Join(tables, ", "))
}

// CreateChangeset previews (dry run) or stores a changeset as pending.
// Needs level propose. The changes are validated against the schema and
// rendered to the SQL a commit would run; nothing is written to the
// database. Stored changesets are audited as data.propose and expire
// after apitypes.DataChangesetExpiry.
func (p *Panel[D]) CreateChangeset(ctx context.Context, a Actor, db *Database[D], req apitypes.DataChangesetRequest) (apitypes.DataChangeset, error) {
	keyed := len(req.KeyChanges) > 0
	switch {
	case keyed && len(req.Changes) > 0:
		return apitypes.DataChangeset{}, invalid("a changeset has row changes or key changes, not both")
	case len(req.Changes) == 0 && !keyed:
		return apitypes.DataChangeset{}, invalid("a changeset needs at least one change")
	case len(req.Changes) > apitypes.DataChangesetMaxRows || len(req.KeyChanges) > apitypes.DataChangesetMaxRows:
		return apitypes.DataChangeset{}, invalid("a changeset has at most %d changes; split it", apitypes.DataChangesetMaxRows)
	case len(req.Message) > 1000:
		return apitypes.DataChangeset{}, invalid("the message is longer than 1000 characters")
	case a.Kind != "user" && a.Kind != "token":
		return apitypes.DataChangeset{}, invalid("changesets need a user or token as author")
	}
	tg, err := p.ready(ctx, db, apitypes.LevelPropose, "proposing changes")
	if err != nil {
		return apitypes.DataChangeset{}, err
	}
	var sql, what string
	if keyed {
		k, err := keys(tg, "changing keys")
		if err != nil {
			return apitypes.DataChangeset{}, err
		}
		if err := checkSensitiveKeyChanges(tg, req.KeyChanges); err != nil {
			return apitypes.DataChangeset{}, err
		}
		if sql, err = k.RenderKeys(ctx, tg.t, req.KeyChanges); err != nil {
			return apitypes.DataChangeset{}, p.dataError(db, err)
		}
		what = summarizeKeyChanges(req.KeyChanges)
	} else {
		if err := p.checkSensitiveChanges(ctx, a, tg, req.Changes); err != nil {
			return apitypes.DataChangeset{}, err
		}
		err = rereadOnMiss(tg, func() (err error) {
			sql, err = tg.eng.Render(ctx, tg.t, req.Changes)
			return err
		})
		if err != nil {
			return apitypes.DataChangeset{}, p.dataError(db, err)
		}
		what = summarizeChanges(req.Changes)
	}
	if req.DryRun {
		return apitypes.DataChangeset{
			Status: apitypes.ChangesetPreview, Author: a.Name, AuthorKind: a.Kind, Message: req.Message,
			Changes: nonNilChanges(req.Changes), KeyChanges: req.KeyChanges, SQL: sql, ConfirmCommit: db.Perm.ConfirmCommit, CreatedAt: now(),
		}, nil
	}
	at := now()
	cs, err := p.host.CreateChangeset(ctx, Changeset{
		Database: db.ID, Author: a.Name, AuthorKind: a.Kind, UserID: a.UserID, TokenID: a.TokenID,
		Status: apitypes.ChangesetPending, Message: req.Message, Changes: nonNilChanges(req.Changes), KeyChanges: req.KeyChanges, SQL: sql,
		CreatedAt: at, ExpiresAt: at.Add(apitypes.DataChangesetExpiry),
	})
	if err != nil {
		return apitypes.DataChangeset{}, err
	}
	summary := fmt.Sprintf("proposed changeset %d: %s", cs.ID, what)
	if req.Message != "" {
		summary += " (" + req.Message + ")"
	}
	p.audit(ctx, a, db, apitypes.AuditDataPropose, summary, nil)
	return p.changesetFor(ctx, a, tg, cs), nil
}

func (p *Panel[D]) loadChangeset(ctx context.Context, db *Database[D], id int64) (Changeset, error) {
	if err := p.host.ExpireChangesets(ctx, now()); err != nil {
		return Changeset{}, err
	}
	cs, err := p.host.Changeset(ctx, db.ID, id)
	if errors.Is(err, ErrNotFound) {
		return cs, notFound("changeset %d not found in %s", id, db.Name)
	}
	return cs, err
}

// storedTarget is db to show a stored changeset of, also while db can't be
// reached: hides then masks more.
func (p *Panel[D]) storedTarget(ctx context.Context, db *Database[D]) (*target[D], error) {
	tg, err := p.load(ctx, db)
	if err != nil {
		return nil, err
	}
	if err := p.loadSensitive(ctx, tg); err != nil {
		return nil, err
	}
	if tg.access == nil || len(tg.sensitive) == 0 || db.Perm.Sensitive == apitypes.SensitiveVisible {
		return tg, nil
	}
	conn, err := p.host.Connect(ctx, db.Host)
	if err != nil {
		if !errors.Is(err, ErrNotRunning) {
			p.log.Warn("reach a database to mask its changeset", "database", db.Name, "err", err)
		}
		return tg, nil
	}
	return tg, p.useConn(tg, conn)
}

// Changesets returns the database's changesets without their changes,
// newest first (at most 200); status "" means all. Needs level read.
// Changeset has one's changes and SQL.
func (p *Panel[D]) Changesets(ctx context.Context, a Actor, db *Database[D], status apitypes.DataChangesetStatus) ([]apitypes.DataChangesetSummary, error) {
	switch status {
	case "", apitypes.ChangesetPending, apitypes.ChangesetCommitted, apitypes.ChangesetRejected, apitypes.ChangesetExpired, apitypes.ChangesetConflict:
	default:
		return nil, invalid("status must be pending, committed, rejected, expired or conflict")
	}
	if err := RequireLevel(db.Perm, apitypes.LevelRead, "listing changesets"); err != nil {
		return nil, err
	}
	if err := p.host.ExpireChangesets(ctx, now()); err != nil {
		return nil, err
	}
	rows, err := p.host.Changesets(ctx, db.ID, status == apitypes.ChangesetPending, 200)
	if err != nil {
		return nil, err
	}
	if status == "" {
		return rows, nil
	}
	return slices.DeleteFunc(rows, func(r apitypes.DataChangesetSummary) bool { return r.Status != status }), nil
}

// Changeset returns one changeset. Needs level read; masked callers get
// sensitive values masked (changesetFor).
func (p *Panel[D]) Changeset(ctx context.Context, a Actor, db *Database[D], id int64) (apitypes.DataChangeset, error) {
	if err := RequireLevel(db.Perm, apitypes.LevelRead, "reading changesets"); err != nil {
		return apitypes.DataChangeset{}, err
	}
	tg, err := p.storedTarget(ctx, db)
	if err != nil {
		return apitypes.DataChangeset{}, err
	}
	cs, err := p.loadChangeset(ctx, db, id)
	if err != nil {
		return apitypes.DataChangeset{}, err
	}
	return p.changesetFor(ctx, a, tg, cs), nil
}

func (p *Panel[D]) decidable(ctx context.Context, db *Database[D], id int64, verb string) (Changeset, error) {
	cs, err := p.loadChangeset(ctx, db, id)
	if err != nil {
		return cs, err
	}
	if cs.Status != apitypes.ChangesetPending {
		return cs, conflict("changeset %d is %s; only pending changesets can be %s", id, cs.Status, verb)
	}
	if !p.deciding.claim(id) {
		return cs, conflict("changeset %d is being decided by someone else; refresh in a moment", id)
	}
	return cs, nil
}

// Commit revalidates and commits a pending changeset: one's own with
// level write, anyone's (approving) with Approve. Production needs
// req.Confirm to be the database's ConfirmName. Rows that no longer match
// what the author saw fail the whole changeset: it ends as conflict, with
// the rows listed, and nothing is written. Audited as data.commit (with
// the SQL as detail) and, for someone else's, data.approve, also when the
// changeset ended (expired by a restore) while it was being written.
func (p *Panel[D]) Commit(ctx context.Context, a Actor, db *Database[D], id int64, req apitypes.DataCommitRequest) (apitypes.DataChangeset, error) {
	cs, err := p.loadChangeset(ctx, db, id)
	if err != nil {
		return apitypes.DataChangeset{}, err
	}
	own := isAuthor(a, cs)
	if own {
		if err := RequireLevel(db.Perm, apitypes.LevelWrite, "committing your own changeset"); err != nil {
			return apitypes.DataChangeset{}, err
		}
	} else if !db.Perm.Approve {
		return apitypes.DataChangeset{}, forbidden("committing someone else's changeset approves it, which needs the Approver role or Full access here (%s)", Why(db.Perm))
	}
	if db.Perm.ConfirmCommit && req.Confirm != db.ConfirmName {
		return apitypes.DataChangeset{}, invalid("%s is production: confirm with %s (%s) to commit", db.Name, p.words.ConfirmWhat, db.ConfirmName)
	}
	tg, err := p.load(ctx, db)
	if err != nil {
		return apitypes.DataChangeset{}, err
	}
	if tg.access == nil {
		return apitypes.DataChangeset{}, p.errNotSetUp(db)
	}
	if err := p.connect(ctx, tg); err != nil {
		return apitypes.DataChangeset{}, err
	}
	changes, keyed := cs.Changes, len(cs.KeyChanges) > 0
	var k data.Keys
	if keyed {
		if k, err = keys(tg, "changing keys"); err != nil {
			return apitypes.DataChangeset{}, err
		}
		if err := checkSensitiveKeyChanges(tg, cs.KeyChanges); err != nil {
			return apitypes.DataChangeset{}, err
		}
	} else if err := p.checkSensitiveChanges(ctx, a, tg, changes); err != nil {
		return apitypes.DataChangeset{}, err
	}
	if cs, err = p.decidable(ctx, db, id, "committed"); err != nil {
		return apitypes.DataChangeset{}, err
	}
	defer p.deciding.done(id)

	if err := p.ensureGrants(ctx, tg, tg.call(a, true)); err != nil {
		return apitypes.DataChangeset{}, err
	}
	d := Decision{Database: db.ID, ID: id, Status: apitypes.ChangesetCommitted, DecidedAt: now(), DecidedBy: a.Name}
	var res data.CommitResult
	if keyed {
		res, err = k.CommitKeys(ctx, tg.t, tg.call(a, true), cs.KeyChanges)
	} else {
		res, err = tg.eng.Commit(ctx, tg.t, tg.call(a, true), changes)
	}
	if err != nil {
		return apitypes.DataChangeset{}, p.dataError(db, err)
	}
	outcome, rows := apitypes.OutcomeOK, int64(0)
	if len(res.Conflicts) > 0 {
		d.Status, d.Conflicts, outcome = apitypes.ChangesetConflict, res.Conflicts, apitypes.OutcomeConflict
	} else {
		d.RowsAffected = res.RowsAffected
		for _, n := range res.RowsAffected {
			rows += n
		}
	}

	ctx = context.WithoutCancel(ctx)
	decided, undecided := p.host.DecideChangeset(ctx, d)
	what := summarizeChanges(changes)
	if keyed {
		what = summarizeKeyChanges(cs.KeyChanges)
	}
	summary := fmt.Sprintf("committed changeset %d: %s, %d rows", id, what, rows)
	partly := apitypes.PartlyWritten(res.Conflicts)
	switch {
	case partly:
		summary = fmt.Sprintf("changeset %d failed halfway: %s; part of it was written", id, what)
	case outcome == apitypes.OutcomeConflict:
		summary = fmt.Sprintf("changeset %d conflicted with current data; nothing was written", id)
	}
	if !own {
		summary += ", proposed by " + cs.Author
	}
	p.audit(ctx, a, db, apitypes.AuditDataCommit, summary, &AuditDetail{
		SQL: res.SQL, Rows: rows, Duration: res.Duration, Outcome: outcome,
	})
	if !own && outcome == apitypes.OutcomeOK {
		p.audit(ctx, a, db, apitypes.AuditDataApprove, fmt.Sprintf("approved changeset %d by %s", id, cs.Author), nil)
	}
	if errors.Is(undecided, ErrNotFound) {
		wrote := "nothing was written"
		switch {
		case partly:
			wrote = "part of it was written to " + db.Name
		case outcome == apitypes.OutcomeOK:
			wrote = "its changes were written to " + db.Name
		}
		return apitypes.DataChangeset{}, conflict("changeset %d ended while it was being committed; %s", id, wrote)
	}
	if undecided != nil {
		return apitypes.DataChangeset{}, fmt.Errorf("record the decision on changeset %d: %w", id, undecided)
	}
	return p.changesetFor(ctx, a, tg, decided), nil
}

// Reject rejects a pending changeset: someone with Approve, or its author
// withdrawing it. Audited as data.reject.
func (p *Panel[D]) Reject(ctx context.Context, a Actor, db *Database[D], id int64, req apitypes.DataRejectRequest) (apitypes.DataChangeset, error) {
	if len(req.Reason) > 1000 {
		return apitypes.DataChangeset{}, invalid("the reason is longer than 1000 characters")
	}
	cs, err := p.loadChangeset(ctx, db, id)
	if err != nil {
		return apitypes.DataChangeset{}, err
	}
	if !isAuthor(a, cs) && !db.Perm.Approve {
		return apitypes.DataChangeset{}, forbidden("only its author, and those with the Approver role or Full access here, can reject changeset %d", id)
	}
	tg, err := p.storedTarget(ctx, db)
	if err != nil {
		return apitypes.DataChangeset{}, err
	}
	if _, err := p.decidable(ctx, db, id, "rejected"); err != nil {
		return apitypes.DataChangeset{}, err
	}
	defer p.deciding.done(id)
	decided, err := p.host.DecideChangeset(ctx, Decision{
		Database: db.ID, ID: id, Status: apitypes.ChangesetRejected, DecidedAt: now(), DecidedBy: a.Name, Reason: req.Reason,
	})
	if errors.Is(err, ErrNotFound) {
		return apitypes.DataChangeset{}, conflict("changeset %d is no longer pending", id)
	}
	if err != nil {
		return apitypes.DataChangeset{}, err
	}
	summary := fmt.Sprintf("rejected changeset %d by %s", id, cs.Author)
	if req.Reason != "" {
		summary += ": " + req.Reason
	}
	p.audit(ctx, a, db, apitypes.AuditDataReject, summary, nil)
	return p.changesetFor(ctx, a, tg, decided), nil
}

func nonNilChanges(changes []apitypes.DataChange) []apitypes.DataChange {
	if changes == nil {
		return []apitypes.DataChange{}
	}
	return changes
}
