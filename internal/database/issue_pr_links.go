package database

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/skudra-go/ant"
)

// UpsertIssuePRLink records an idempotent Issue↔PR relation metadata row.
func (s *Store) UpsertIssuePRLink(rec IssuePRLink) error {
	rec.ProjectID = strings.TrimSpace(rec.ProjectID)
	if rec.ProjectID == "" || rec.IssueNumber <= 0 || rec.PRNumber <= 0 {
		return errors.New("issue pr link requires project, issue number and pr number")
	}
	if strings.TrimSpace(rec.Relation) == "" {
		rec.Relation = "refs"
	}
	if strings.TrimSpace(rec.PRState) == "" {
		rec.PRState = "open"
	}
	now := s.now()
	ctx := context.Background()
	existing, err := s.db.IssuePRLinks.Where(
		ant.Eq(&IssuePRLinks.ProjectID, rec.ProjectID),
		ant.Eq(&IssuePRLinks.IssueNumber, rec.IssueNumber),
		ant.Eq(&IssuePRLinks.PRNumber, rec.PRNumber),
	).First(ctx)
	if err == nil {
		state := existing.PRState
		if strings.TrimSpace(rec.PRState) != "" && rec.PRState != "open" {
			state = rec.PRState
		}
		url := existing.PRURL
		if strings.TrimSpace(rec.PRURL) != "" {
			url = rec.PRURL
		}
		relation := existing.Relation
		if relation == "" || rec.Relation == "closes" {
			relation = rec.Relation
		}
		source := existing.Source
		if strings.TrimSpace(rec.Source) != "" {
			source = rec.Source
		}
		delivery := existing.Delivery
		if strings.TrimSpace(rec.Delivery) != "" {
			delivery = rec.Delivery
		}
		_, err = s.db.IssuePRLinks.Where(ant.Eq(&IssuePRLinks.ID, existing.ID)).Update(ctx,
			ant.Set(&IssuePRLinks.PRURL, url),
			ant.Set(&IssuePRLinks.Relation, relation),
			ant.Set(&IssuePRLinks.PRState, state),
			ant.Set(&IssuePRLinks.Source, source),
			ant.Set(&IssuePRLinks.Delivery, delivery),
			ant.Set(&IssuePRLinks.UpdatedAt, now),
		)
		if err != nil {
			return fmt.Errorf("update issue pr link %s #%d<->#%d: %w", rec.ProjectID, rec.IssueNumber, rec.PRNumber, err)
		}
		return nil
	}
	if !errors.Is(err, ant.ErrNotFound) {
		return fmt.Errorf("lookup issue pr link: %w", err)
	}
	row := rec
	row.ID = 0
	row.CreatedAt = now
	row.UpdatedAt = now
	if err := s.db.IssuePRLinks.Insert(ctx, &row); err != nil {
		return fmt.Errorf("insert issue pr link: %w", err)
	}
	return nil
}

// UpdateIssuePRState updates all Issue links for a project PR's state.
func (s *Store) UpdateIssuePRState(project string, prNumber int, state string) error {
	project = strings.TrimSpace(project)
	state = strings.TrimSpace(state)
	if project == "" || prNumber <= 0 || state == "" {
		return nil
	}
	_, err := s.db.IssuePRLinks.Where(
		ant.Eq(&IssuePRLinks.ProjectID, project),
		ant.Eq(&IssuePRLinks.PRNumber, prNumber),
	).Update(context.Background(),
		ant.Set(&IssuePRLinks.PRState, state),
		ant.Set(&IssuePRLinks.UpdatedAt, s.now()),
	)
	if err != nil {
		return fmt.Errorf("update issue pr state: %w", err)
	}
	return nil
}

// ListIssuePRLinks returns indexed Issue↔PR relations newest first.
func (s *Store) ListIssuePRLinks(project string, issueNumber, prNumber, limit int) ([]IssuePRLink, error) {
	if limit <= 0 {
		limit = 100
	}
	var conds []ant.Cond
	if p := strings.TrimSpace(project); p != "" {
		conds = append(conds, ant.Eq(&IssuePRLinks.ProjectID, p))
	}
	if issueNumber > 0 {
		conds = append(conds, ant.Eq(&IssuePRLinks.IssueNumber, issueNumber))
	}
	if prNumber > 0 {
		conds = append(conds, ant.Eq(&IssuePRLinks.PRNumber, prNumber))
	}
	q := s.db.IssuePRLinks.Query()
	if len(conds) > 0 {
		q = q.Where(conds...)
	}
	rows, err := q.OrderByDesc(&IssuePRLinks.UpdatedAt).Limit(limit).All(context.Background())
	if err != nil {
		return nil, fmt.Errorf("list issue pr links: %w", err)
	}
	out := make([]IssuePRLink, 0, len(rows))
	for _, row := range rows {
		out = append(out, *row)
	}
	return out, nil
}
