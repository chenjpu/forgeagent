package control

import (
	"github.com/chenjpu/forgeagent/internal/database"
)

// IssuePRLinkRecord is a metadata-only Issue↔PR relation index entry.
type IssuePRLinkRecord struct {
	ProjectID   string
	IssueNumber int
	PRNumber    int
	PRURL       string
	Relation    string
	PRState     string
	Source      string
	Delivery    string
}

// IssuePRLinkBackend indexes Issue↔PR relations in the relational DB.
type IssuePRLinkBackend interface {
	UpsertIssuePRLink(rec IssuePRLinkRecord) error
	UpdateIssuePRState(project string, prNumber int, state string) error
	ListIssuePRLinks(project string, issueNumber, prNumber, limit int) ([]IssuePRLinkRecord, error)
}

func issuePRLinkFromDB(r database.IssuePRLink) IssuePRLinkRecord {
	return IssuePRLinkRecord{
		ProjectID: r.ProjectID, IssueNumber: r.IssueNumber, PRNumber: r.PRNumber,
		PRURL: r.PRURL, Relation: r.Relation, PRState: r.PRState, Source: r.Source, Delivery: r.Delivery,
	}
}

// UpsertIssuePRLink records one Issue↔PR relation entry.
func (b *DBBackend) UpsertIssuePRLink(rec IssuePRLinkRecord) error {
	return b.db.UpsertIssuePRLink(database.IssuePRLink{
		ProjectID: rec.ProjectID, IssueNumber: rec.IssueNumber, PRNumber: rec.PRNumber,
		PRURL: rec.PRURL, Relation: rec.Relation, PRState: rec.PRState, Source: rec.Source, Delivery: rec.Delivery,
	})
}

// UpdateIssuePRState updates all Issue links for a project PR state.
func (b *DBBackend) UpdateIssuePRState(project string, prNumber int, state string) error {
	return b.db.UpdateIssuePRState(project, prNumber, state)
}

// ListIssuePRLinks returns indexed Issue↔PR relations.
func (b *DBBackend) ListIssuePRLinks(project string, issueNumber, prNumber, limit int) ([]IssuePRLinkRecord, error) {
	rows, err := b.db.ListIssuePRLinks(project, issueNumber, prNumber, limit)
	if err != nil {
		return nil, err
	}
	out := make([]IssuePRLinkRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, issuePRLinkFromDB(row))
	}
	return out, nil
}
