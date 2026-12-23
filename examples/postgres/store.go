package main

import (
	"context"
	_ "embed"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dayvian-official/jmap"
)

//go:embed schema.sql
var schema string

// store keeps the lists in PostgreSQL. Every change adds one to the state of
// the account and writes one row in the table change.
type store struct{ db *pgxpool.Pool }

// read runs fn on one snapshot. Without it the objects and the state could come
// from different moments, and a client would miss a change.
func (s *store) read(ctx context.Context, account jmap.ID, fn func(tx pgx.Tx, now int64) error) error {
	snapshot := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	return pgx.BeginTxFunc(ctx, s.db, snapshot, func(tx pgx.Tx) error {
		var now int64
		err := tx.QueryRow(ctx, "SELECT state FROM account WHERE id = $1", account).Scan(&now)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) { // an account without a row is empty
			return err
		}
		return fn(tx, now)
	})
}

func state(n int64) jmap.State { return jmap.State(strconv.FormatInt(n, 10)) }

func (s *store) Get(ctx context.Context, account jmap.ID, ids []jmap.ID, _ []string) (found []Todo, at jmap.State, err error) {
	err = s.read(ctx, account, func(tx pgx.Tx, now int64) error {
		at = state(now)
		// A nil list becomes NULL, which asks for everything.
		rows, err := tx.Query(ctx, "SELECT id, title, done FROM todo WHERE account = $1 AND ($2::text[] IS NULL OR id = ANY($2)) ORDER BY id", account, ids)
		if err != nil {
			return err
		}
		found, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Todo])
		return err
	})
	return found, at, err
}

func (s *store) Changes(ctx context.Context, account jmap.ID, since jmap.State, max int) (out jmap.Changes, err error) {
	err = s.read(ctx, account, func(tx pgx.Tx, now int64) error {
		out, err = changes(ctx, tx, account, since, now, max)
		return err
	})
	return out, err
}

func changes(ctx context.Context, tx pgx.Tx, account jmap.ID, since jmap.State, now int64, max int) (jmap.Changes, error) {
	from, err := strconv.ParseInt(string(since), 10, 64)
	if err != nil || from < 0 || from > now {
		return jmap.Changes{}, jmap.ErrCannotCalculateChanges
	}
	// One row is about one object, so max rows never give too many IDs.
	to := min(now, from+int64(max))
	rows, err := tx.Query(ctx, `
		SELECT id, (array_agg(kind ORDER BY state))[1], (array_agg(kind ORDER BY state DESC))[1]
		FROM change WHERE account = $1 AND state > $2 AND state <= $3
		GROUP BY id ORDER BY id`, account, from, to)
	if err != nil {
		return jmap.Changes{}, err
	}
	out := jmap.Changes{New: state(to), More: to < now}
	var id jmap.ID
	var first, last string
	_, err = pgx.ForEachRow(rows, []any{&id, &first, &last}, func() error {
		switch {
		case first == "created" && last == "destroyed": // came and went
		case first == "created":
			out.Created = append(out.Created, id)
		case last == "destroyed":
			out.Destroyed = append(out.Destroyed, id)
		default:
			out.Updated = append(out.Updated, id)
		}
		return nil
	})
	return out, err
}

func (s *store) Query(ctx context.Context, account jmap.ID, q jmap.Query[Filter]) (out jmap.Result, err error) {
	err = s.read(ctx, account, func(tx pgx.Tx, now int64) error {
		all, err := search(ctx, tx, account, q.Filter, q.Sort)
		if err != nil {
			return err
		}
		out, err = q.Page(all, state(now))
		out.Changes = true
		return err
	})
	return out, err
}

func (s *store) QueryChanges(ctx context.Context, account jmap.ID, q jmap.Since[Filter]) (out jmap.Delta, err error) {
	err = s.read(ctx, account, func(tx pgx.Tx, now int64) error {
		all, err := search(ctx, tx, account, q.Filter, q.Sort)
		if err != nil {
			return err
		}
		ch, err := changes(ctx, tx, account, q.State, now, q.Max)
		if err != nil {
			return err
		}
		out, err = q.Delta(all, ch)
		return err
	})
	return out, err
}

// search returns all IDs that match. That is fine for a to-do list. For a long
// list, let the database count and cut out the part that the client wants.
func search(ctx context.Context, tx pgx.Tx, account jmap.ID, f *jmap.Filter[Filter], sort []jmap.Sort) ([]jmap.ID, error) {
	args := []any{account}
	where, err := condition(f, &args)
	if err != nil {
		return nil, err
	}
	var order strings.Builder
	for _, by := range sort {
		if by.Property != "title" {
			return nil, jmap.ErrUnsupportedSort
		}
		order.WriteString(`lower(title) COLLATE "C"`)
		if by.Descending {
			order.WriteString(" DESC")
		}
		order.WriteString(", ")
	}
	// The ID at the end gives equal titles a fixed order.
	rows, err := tx.Query(ctx, "SELECT id FROM todo WHERE account = $1 AND "+where+" ORDER BY "+order.String()+"id", args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[jmap.ID])
}

// condition turns a filter into SQL. What the client sent only goes into args.
func condition(f *jmap.Filter[Filter], args *[]any) (string, error) {
	if f == nil {
		return "true", nil
	}
	arg := func(v any) string {
		*args = append(*args, v)
		return "$" + strconv.Itoa(len(*args))
	}
	if f.Operator == "" {
		parts := []string{"true"}
		if f.Condition.Done != nil {
			parts = append(parts, "done = "+arg(*f.Condition.Done))
		}
		if f.Condition.Text != "" {
			if strings.ContainsRune(f.Condition.Text, 0) {
				return "false", nil // no title has it, and PostgreSQL refuses it
			}
			parts = append(parts, "strpos(lower(title), lower("+arg(f.Condition.Text)+")) > 0")
		}
		return "(" + strings.Join(parts, " AND ") + ")", nil
	}
	with, start := " OR ", "false"
	if f.Operator == "AND" {
		with, start = " AND ", "true"
	}
	parts := []string{start}
	for i := range f.Conditions {
		part, err := condition(&f.Conditions[i], args)
		if err != nil {
			return "", err
		}
		parts = append(parts, part)
	}
	all := "(" + strings.Join(parts, with) + ")"
	if f.Operator == "NOT" {
		all = "(NOT " + all + ")"
	}
	return all, nil
}

func (s *store) Write(ctx context.Context, account jmap.ID, fn func(jmap.Tx[Todo]) error) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO account (id) VALUES ($1) ON CONFLICT DO NOTHING", account); err != nil {
			return err
		}
		// Others wait here until this transaction ends. So states become
		// visible in order, and nobody skips one that is still to come.
		if _, err := tx.Exec(ctx, "SELECT FROM account WHERE id = $1 FOR UPDATE", account); err != nil {
			return err
		}
		return fn(&todoTx{ctx, tx, account})
	})
}

type todoTx struct {
	ctx     context.Context
	tx      pgx.Tx
	account jmap.ID
}

func (t *todoTx) State() (jmap.State, error) {
	var now int64
	err := t.tx.QueryRow(t.ctx, "SELECT state FROM account WHERE id = $1", t.account).Scan(&now)
	return state(now), err
}

// one changes one object inside a savepoint. If the database refuses it, only
// this object is undone, and the transaction can go on.
func (t *todoTx) one(fn func(tx pgx.Tx) error) error {
	err := pgx.BeginFunc(t.ctx, t.tx, fn) // inside a transaction this is a savepoint
	if e, ok := errors.AsType[*pgconn.PgError](err); ok && e.ConstraintName == "todo_title" {
		return jmap.Invalid("this title is already on the list", "title")
	}
	return err
}

// log gives the account a new state and records what changed in it.
func (t *todoTx) log(tx pgx.Tx, id jmap.ID, kind string) error {
	_, err := tx.Exec(t.ctx, `
		WITH next AS (UPDATE account SET state = state + 1 WHERE id = $1 RETURNING state)
		INSERT INTO change (account, state, id, kind) SELECT $1, state, $2, $3 FROM next`, t.account, id, kind)
	return err
}

func check(v *Todo) error {
	if v.Title == "" {
		return jmap.Invalid("a title is required", "title")
	}
	// JSON can contain this character, but a text in PostgreSQL cannot.
	if strings.ContainsRune(v.Title, 0) {
		return jmap.Invalid("the title has a character that is not allowed", "title")
	}
	return nil
}

func (t *todoTx) Create(v *Todo) error {
	if err := check(v); err != nil {
		return err
	}
	return t.one(func(tx pgx.Tx) error {
		// States are never used twice in an account, so neither is the ID.
		err := tx.QueryRow(t.ctx, "INSERT INTO todo (account, id, title, done) SELECT id, 't' || state, $2, $3 FROM account WHERE id = $1 RETURNING id",
			t.account, v.Title, v.Done).Scan(&v.ID)
		if err != nil {
			return err
		}
		return t.log(tx, v.ID, "created")
	})
}

func (t *todoTx) Update(id jmap.ID, change func(*Todo) error) error {
	return t.one(func(tx pgx.Tx) error {
		v := Todo{ID: id}
		err := tx.QueryRow(t.ctx, "SELECT title, done FROM todo WHERE account = $1 AND id = $2", t.account, id).Scan(&v.Title, &v.Done)
		if errors.Is(err, pgx.ErrNoRows) {
			return jmap.ErrNotFound
		}
		if err != nil {
			return err
		}
		if err := change(&v); err != nil {
			return err
		}
		if err := check(&v); err != nil {
			return err
		}
		if _, err := tx.Exec(t.ctx, "UPDATE todo SET title = $3, done = $4 WHERE account = $1 AND id = $2", t.account, id, v.Title, v.Done); err != nil {
			return err
		}
		return t.log(tx, id, "updated")
	})
}

func (t *todoTx) Destroy(id jmap.ID) error {
	return t.one(func(tx pgx.Tx) error {
		done, err := tx.Exec(t.ctx, "DELETE FROM todo WHERE account = $1 AND id = $2", t.account, id)
		if err != nil {
			return err
		}
		if done.RowsAffected() == 0 {
			return jmap.ErrNotFound
		}
		return t.log(tx, id, "destroyed")
	})
}
