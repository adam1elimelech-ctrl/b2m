package app

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
)

// B2ME Verify: an outside app asks "is this a real person living in the area?".
// The resident sees the request in B2ME and approves or refuses it. The client only ever
// receives yes/no, the neighbourhood and the level: never a name, phone or address.
func (a *App) verifyRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/v1/verify/requests", a.h(a.v1Create))
	m.HandleFunc("GET /api/v1/verify/requests/{id}", a.h(a.v1Get))
	m.HandleFunc("GET /api/verify/{id}", a.h(a.verifyInfo))
	m.HandleFunc("POST /api/verify/{id}/decide", a.h(a.verifyDecide))
}

type vclient struct {
	ID    int64
	Name  string
	Price float64
}

func (a *App) clientFromKey(r *http.Request) (*vclient, error) {
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !strings.HasPrefix(key, "b2me_") {
		return nil, errf(401, "missing or invalid API key")
	}
	var c vclient
	err := a.DB.QueryRowContext(r.Context(), "select id, name, price_per_check from verify_clients where key_hash=$1 and active", a.hash("key:"+key)).Scan(&c.ID, &c.Name, &c.Price)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errf(401, "missing or invalid API key")
	}
	return &c, err
}

func (a *App) v1Create(w http.ResponseWriter, r *http.Request) (any, error) {
	if !a.modules(r.Context()).Verify {
		return nil, errf(503, "verify is switched off")
	}
	c, err := a.clientFromKey(r)
	if err != nil {
		return nil, err
	}
	var id string
	if err := a.DB.QueryRowContext(r.Context(), "insert into verify_requests (client_id) values ($1) returning id", c.ID).Scan(&id); err != nil {
		return nil, err
	}
	base := a.Cfg.BaseURL
	if base == "" {
		base = "https://" + r.Host
	}
	return map[string]any{"id": id, "status": "pending", "url": base + "/v/" + id}, nil
}

func (a *App) v1Get(w http.ResponseWriter, r *http.Request) (any, error) {
	c, err := a.clientFromKey(r)
	if err != nil {
		return nil, err
	}
	// Requests left open for 24 hours expire.
	_, _ = a.DB.ExecContext(r.Context(), "update verify_requests set status='expired' where status='pending' and created_at < now() - interval '24 hours'")
	return a.rowJSON(r.Context(), "select id, status, verified, area, level, completed_at from verify_requests where id::text=$1 and client_id=$2", r.PathValue("id"), c.ID)
}

func (a *App) verifyInfo(w http.ResponseWriter, r *http.Request) (any, error) {
	return a.rowJSON(r.Context(), `select q.id, q.status, c.name as client, c.plan, c.brand_color
		from verify_requests q join verify_clients c on c.id=q.client_id where q.id::text=$1`, r.PathValue("id"))
}

func (a *App) verifyDecide(w http.ResponseWriter, r *http.Request) (any, error) {
	res, err := a.mustResident(r)
	if err != nil {
		return nil, err
	}
	var in struct{ Approve bool }
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	ctx := r.Context()
	var clientName string
	var price float64
	if err := a.DB.QueryRowContext(ctx, `select c.name, c.price_per_check from verify_requests q join verify_clients c on c.id=q.client_id
		where q.id::text=$1 and q.status='pending'`, r.PathValue("id")).Scan(&clientName, &price); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errf(409, "הבקשה כבר טופלה או פג תוקפה")
		}
		return nil, err
	}
	if !in.Approve {
		_, err := a.DB.ExecContext(ctx, "update verify_requests set status='denied', completed_at=now() where id::text=$1", r.PathValue("id"))
		a.privacy(ctx, res.ID, "resident", "verify-denied", map[string]any{"client": clientName})
		return map[string]string{"status": "denied"}, err
	}
	verified := res.Level >= 2
	var area any
	if verified {
		area = strings.Trim(res.Hood+", "+res.City, ", ")
	}
	if _, err := a.DB.ExecContext(ctx, `update verify_requests set status='approved', resident_id=$2, verified=$3, area=$4, level=$5, charged=$6, completed_at=now() where id::text=$1`,
		r.PathValue("id"), res.ID, verified, area, res.Level, price); err != nil {
		return nil, err
	}
	a.privacy(ctx, res.ID, "resident", "verify-share", map[string]any{"client": clientName, "verified": verified, "area": area})
	return map[string]any{"status": "approved", "verified": verified, "area": area, "level": res.Level}, nil
}
