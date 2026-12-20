package sqlitejournal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"mcp-telegram/internal/operations"
	"mcp-telegram/internal/publication"
)

// History projects only receipt data. Never load the draft payload or the
// publication text into the response. Apply pagination after checking routes.
func (s *Store) History(ctx context.Context, f operations.Filter, id string, targets *publication.Targets) (operations.History, error) {
	out := operations.History{Items: []operations.Receipt{}}
	from, to, err := f.Bounds()
	if err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT * FROM (
 SELECT a.id, 'post' AS kind, a.channel, a.message_thread_id, a.created,
 CASE WHEN r.state='rejected' THEN 'rejected' WHEN r.state='delivery_unknown' THEN 'needs_review'
 WHEN r.state IN ('preparing','pending') AND a.state='pending' THEN 'awaiting_approval' ELSE a.state END AS status,
 CASE WHEN a.state='published' THEN COALESCE(m.message_ids,json_array(a.message_id)) ELSE '[]' END
 FROM articles a LEFT JOIN article_media_messages m ON m.publication_id=a.id LEFT JOIN reviews r ON r.id=a.id
 WHERE a.created>=?1 AND a.created<?2 AND (?3='' OR a.id=?3)
 UNION ALL SELECT d.id,'digest',d.channel,d.message_thread_id,d.created,
 CASE WHEN max(p.state='unknown') THEN 'unknown' WHEN d.active THEN 'publishing'
 WHEN min(p.state='sent') THEN 'published' WHEN max(p.state='sent') THEN 'partial' ELSE 'failed' END,
 json_group_array(p.message_id ORDER BY p.number) FILTER(WHERE p.state='sent')
 FROM publications d JOIN parts p ON p.publication_id=d.id WHERE d.created>=?1 AND d.created<?2 AND (?3='' OR d.id=?3)
 GROUP BY d.id
 ) WHERE (?4='' OR status=?4) ORDER BY created DESC,id DESC`, from, to, id, f.Status)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	skip := f.Offset
	for rows.Next() {
		var r operations.Receipt
		var created float64
		var messages, chat string
		var thread int64
		if err = rows.Scan(&r.ID, &r.Kind, &chat, &thread, &created, &r.Status, &messages); err != nil {
			return out, err
		}
		route, e := targets.Check(chat, thread)
		if e != nil || f.Target != "" && route.TargetChatID != f.Target {
			continue
		}
		if skip > 0 {
			skip--
			continue
		}
		if len(out.Items) == f.Limit {
			out.NextOffset = f.Offset + f.Limit
			break
		}
		r.Route = route
		r.Created = time.Unix(int64(created), 0).UTC().Format(time.RFC3339)
		if err = json.Unmarshal([]byte(messages), &r.Messages); err != nil {
			return out, err
		}
		out.Items = append(out.Items, r)
	}
	return out, rows.Err()
}

func (s *Store) Operation(ctx context.Context, id string, token bool) (operations.Record, error) {
	var r operations.Record
	key := "id"
	if token {
		key = "token"
	}
	var state, payload string
	var revision int
	err := s.db.QueryRowContext(ctx, "SELECT payload,state,revision FROM message_ops WHERE "+key+"=?", id).Scan(&payload, &state, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return r, publication.Code("operation_not_found")
	}
	if err != nil {
		return r, err
	}
	if err = json.Unmarshal([]byte(payload), &r); err != nil {
		return r, err
	}
	if state == "needs_review" && r.State != state {
		r.Error = "interrupted"
		for i, v := range r.Results {
			if v.State == "executing" {
				r.Results[i].State = state
			}
		}
	}
	r.State = state
	r.Revision = revision
	return r, nil
}

// SetPublicationLimit configures the same hourly quota for copy and forward
// as for posts and digests. Call once before starting workers.
func (s *Store) SetPublicationLimit(limit int) { s.publicationLimit = limit }

// Revision is an optimistic lock. Only the winner can begin a network call.
func (s *Store) SaveOperation(ctx context.Context, r *operations.Record) error {
	payload, err := json.Marshal(r)
	if err != nil {
		return err
	}
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		var result sql.Result
		var err error
		if r.Revision == 0 {
			result, err = tx.ExecContext(ctx, "INSERT INTO message_ops(id,token,state,revision,payload) VALUES(?,?,?,1,?) ON CONFLICT(id) DO NOTHING", r.ID, r.Token, r.State, string(payload))
		} else {
			result, err = tx.ExecContext(ctx, "UPDATE message_ops SET state=?,revision=revision+1,payload=? WHERE id=? AND token=? AND revision=?", r.State, string(payload), r.ID, r.Token, r.Revision)
		}
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return publication.Code("operation_changed")
		}
		// Reserve exactly once, including when a private approval is required.
		// A full quota rolls back the operation before any outbound request.
		if r.Revision == 0 && (r.Action == "copy" || r.Action == "forward") {
			if s.publicationLimit > 0 {
				if err := checkPublicationLimit(ctx, tx, s.publicationLimit); err != nil {
					return err
				}
			}
			_, err = tx.ExecContext(ctx, "INSERT INTO transfer_claims(operation_id,created) VALUES(?,?)", r.ID, now())
		}
		return err
	})
	if err != nil {
		return err
	}
	r.Revision++
	return nil
}
