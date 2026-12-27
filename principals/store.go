package principals

import (
	"context"

	"github.com/dayvian-official/jmap"
)

// withAccounts fills in Accounts, for which the server has to describe them.
func withAccounts(s *jmap.Server, store jmap.Reader[Principal]) jmap.Reader[Principal] {
	r := reader{store, s}
	if w, ok := store.(jmap.Writer[Principal]); ok {
		return writer{r, w}
	}
	if w, ok := store.(jmap.Separate[Principal]); ok {
		return separate{r, w}
	}
	return r
}

type reader struct {
	jmap.Reader[Principal]
	server *jmap.Server
}

func (r reader) fill(ctx context.Context, p *Principal) {
	p.Accounts = nil
	if len(p.Open) == 0 {
		return
	}
	p.Accounts = Accounts{}
	for _, a := range p.Open {
		p.Accounts[a.ID] = r.server.AccountInfo(jmap.UserFrom(ctx), a)
	}
}

func (r reader) Get(ctx context.Context, account jmap.ID, ids []jmap.ID, properties []string) ([]Principal, jmap.State, error) {
	list, state, err := r.Reader.Get(ctx, account, ids, properties)
	for i := range list {
		r.fill(ctx, &list[i])
	}
	return list, state, err
}

type writer struct {
	reader
	w jmap.Writer[Principal]
}

func (w writer) Write(ctx context.Context, account jmap.ID, fn func(jmap.Tx[Principal]) error) error {
	return w.w.Write(ctx, account, func(t jmap.Tx[Principal]) error { return fn(tx{t, w.reader, ctx}) })
}

type tx struct {
	jmap.Tx[Principal]
	reader
	ctx context.Context
}

func (t tx) Create(p *Principal) error {
	err := t.Tx.Create(p)
	t.fill(t.ctx, p)
	return err
}

type separate struct {
	reader
	jmap.Separate[Principal]
}

func (s separate) Create(ctx context.Context, account jmap.ID, p *Principal) error {
	err := s.Separate.Create(ctx, account, p)
	s.fill(ctx, p)
	return err
}
