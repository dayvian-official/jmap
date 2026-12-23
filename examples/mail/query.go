package main

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/mail"
)

var sorts = []string{"receivedAt", "sentAt", "size", "from", "to", "subject", "hasKeyword", "allInThreadHaveKeyword", "someInThreadHaveKeyword"}

func contains(s, search string) bool {
	s = strings.ToLower(s)
	for _, w := range mail.Words(search) {
		if !strings.Contains(s, strings.ToLower(w)) {
			return false
		}
	}
	return true
}

func people(list []mail.Address) string {
	var out []string
	for _, a := range list {
		if a.Name != nil {
			out = append(out, *a.Name)
		}
		out = append(out, a.Email)
	}
	return strings.Join(out, " ")
}

func subject(e email) string {
	if e.Summary.Subject == nil {
		return ""
	}
	return *e.Summary.Subject
}

// threadKeyword counts the messages in a conversation, and those with a
// keyword.
func (a *box) threadKeyword(thread jmap.ID, keyword string) (total, with int) {
	for _, e := range a.emails {
		if e.ThreadID == thread {
			total++
			if e.Keywords[keyword] {
				with++
			}
		}
	}
	return total, with
}

func (a *box) match(e email, f mail.EmailFilter) bool {
	thread := func(keyword string, ok func(total, with int) bool) bool {
		return keyword == "" || ok(a.threadKeyword(e.ThreadID, keyword))
	}
	other := f.InMailboxOtherThan == nil
	for id := range e.MailboxIDs {
		other = other || !slices.Contains(f.InMailboxOtherThan, id)
	}
	header := f.Header == nil
	for _, h := range e.headers {
		if !header && strings.EqualFold(h.Name, f.Header[0]) {
			header = len(f.Header) == 1 || contains(h.Value, f.Header[1])
		}
	}
	s := e.Summary
	everything := strings.Join([]string{people(s.From), people(s.To), people(s.Cc), people(s.Bcc), subject(e), e.text}, " ")
	return (f.InMailbox == "" || e.MailboxIDs[f.InMailbox]) && other && header &&
		(f.Before == nil || e.ReceivedAt.Before(f.Before.Time)) &&
		(f.After == nil || !e.ReceivedAt.Before(f.After.Time)) &&
		(f.MinSize == nil || e.Size >= *f.MinSize) &&
		(f.MaxSize == nil || e.Size < *f.MaxSize) &&
		thread(f.AllInThreadHaveKeyword, func(total, with int) bool { return with == total }) &&
		thread(f.SomeInThreadHaveKeyword, func(_, with int) bool { return with > 0 }) &&
		thread(f.NoneInThreadHaveKeyword, func(_, with int) bool { return with == 0 }) &&
		(f.HasKeyword == "" || e.Keywords[f.HasKeyword]) &&
		(f.NotKeyword == "" || !e.Keywords[f.NotKeyword]) &&
		(f.HasAttachment == nil || *f.HasAttachment == s.HasAttachment) &&
		contains(everything, f.Text) && contains(people(s.From), f.From) && contains(people(s.To), f.To) &&
		contains(people(s.Cc), f.Cc) && contains(people(s.Bcc), f.Bcc) &&
		contains(subject(e), f.Subject) && contains(e.text, f.Body)
}

func first(list []mail.Address) string {
	if len(list) == 0 {
		return ""
	}
	if n := list[0].Name; n != nil && *n != "" {
		return strings.ToLower(*n)
	}
	return strings.ToLower(list[0].Email)
}

func truth(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (a *box) compare(x, y email, by jmap.Sort) int {
	switch by.Property {
	case "receivedAt":
		return x.ReceivedAt.Compare(y.ReceivedAt.Time)
	case "sentAt":
		if x.Summary.SentAt == nil || y.Summary.SentAt == nil {
			return cmp.Compare(truth(x.Summary.SentAt != nil), truth(y.Summary.SentAt != nil))
		}
		return x.Summary.SentAt.Compare(y.Summary.SentAt.Time)
	case "size":
		return cmp.Compare(x.Size, y.Size)
	case "from":
		return strings.Compare(first(x.Summary.From), first(y.Summary.From))
	case "to":
		return strings.Compare(first(x.Summary.To), first(y.Summary.To))
	case "subject":
		return strings.Compare(base(x.Summary), base(y.Summary))
	case "hasKeyword":
		return cmp.Compare(truth(x.Keywords[by.Keyword]), truth(y.Keywords[by.Keyword]))
	}
	value := func(e email) int {
		total, with := a.threadKeyword(e.ThreadID, by.Keyword)
		return truth(with == total || with > 0 && by.Property == "someInThreadHaveKeyword")
	}
	return cmp.Compare(value(x), value(y))
}

// list returns the complete result of a search, and whether the place of every
// message depends on nothing but that message.
func (a *box) list(f *jmap.Filter[mail.EmailFilter], sort []jmap.Sort, collapse bool) (ids []jmap.ID, simple bool) {
	simple = !collapse
	for _, by := range sort {
		simple = simple && !strings.Contains(by.Property, "Thread")
	}
	var usesThreads func(*jmap.Filter[mail.EmailFilter]) bool
	usesThreads = func(f *jmap.Filter[mail.EmailFilter]) bool {
		c := f.Condition
		return c.AllInThreadHaveKeyword+c.SomeInThreadHaveKeyword+c.NoneInThreadHaveKeyword != "" ||
			slices.ContainsFunc(f.Conditions, func(f jmap.Filter[mail.EmailFilter]) bool { return usesThreads(&f) })
	}
	simple = simple && (f == nil || !usesThreads(f))

	found := slices.DeleteFunc(pick(a.emails, nil), func(e email) bool {
		return !f.Match(func(c mail.EmailFilter) bool { return a.match(e, c) })
	})
	slices.SortFunc(found, func(x, y email) int {
		for _, by := range sort {
			c := a.compare(x, y, by)
			if by.Descending {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return cmp.Compare(x.ID, y.ID)
	})
	seen := map[jmap.ID]bool{}
	for _, e := range found {
		if !collapse || !seen[e.ThreadID] {
			ids = append(ids, e.ID)
		}
		seen[e.ThreadID] = true
	}
	return ids, simple
}

func (s emailStore) Query(_ context.Context, account jmap.ID, q mail.EmailQuery) (out jmap.Result, err error) {
	err = s.read(account, func(a *box) error {
		ids, simple := a.list(q.Filter, q.Sort, q.CollapseThreads)
		out, err = q.Page(ids, a.state("Email"))
		out.Changes = simple
		return err
	})
	return out, err
}

func (s emailStore) QueryChanges(ctx context.Context, account jmap.ID, q mail.EmailSince) (jmap.Delta, error) {
	ch, err := s.Changes(ctx, account, q.State, max(q.Max, 1))
	if err != nil {
		return jmap.Delta{}, err
	}
	var ids []jmap.ID
	err = s.read(account, func(a *box) error {
		var simple bool
		if ids, simple = a.list(q.Filter, q.Sort, q.CollapseThreads); !simple || !ch.More && a.state("Email") != ch.New {
			return jmap.ErrCannotCalculateChanges
		}
		return nil
	})
	if err != nil {
		return jmap.Delta{}, err
	}
	return q.Delta(ids, ch)
}

func (s submissionStore) Query(_ context.Context, account jmap.ID, q jmap.Query[mail.SubmissionFilter]) (out jmap.Result, err error) {
	err = s.read(account, func(a *box) error {
		found := slices.DeleteFunc(pick(a.submissions, nil), func(v mail.Submission) bool {
			return !q.Filter.Match(func(f mail.SubmissionFilter) bool {
				return (f.IdentityIDs == nil || slices.Contains(f.IdentityIDs, v.IdentityID)) &&
					(f.EmailIDs == nil || slices.Contains(f.EmailIDs, v.EmailID)) &&
					(f.ThreadIDs == nil || slices.Contains(f.ThreadIDs, v.ThreadID)) &&
					(f.UndoStatus == "" || f.UndoStatus == v.UndoStatus) &&
					(f.Before == nil || v.SendAt.Before(f.Before.Time)) &&
					(f.After == nil || !v.SendAt.Before(f.After.Time))
			})
		})
		for _, by := range q.Sort {
			if !slices.Contains([]string{"emailId", "threadId", "sentAt"}, by.Property) {
				return jmap.ErrUnsupportedSort
			}
		}
		slices.SortFunc(found, func(x, y mail.Submission) int {
			for _, by := range q.Sort {
				c := x.SendAt.Compare(y.SendAt.Time)
				if by.Property == "emailId" {
					c = cmp.Compare(x.EmailID, y.EmailID)
				} else if by.Property == "threadId" {
					c = cmp.Compare(x.ThreadID, y.ThreadID)
				}
				if by.Descending {
					c = -c
				}
				if c != 0 {
					return c
				}
			}
			return cmp.Compare(x.ID, y.ID)
		})
		ids := make([]jmap.ID, len(found))
		for i, v := range found {
			ids[i] = v.ID
		}
		out, err = q.Page(ids, a.state("EmailSubmission"))
		return err
	})
	return out, err
}
