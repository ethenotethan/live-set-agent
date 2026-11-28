package api

import (
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ethenotethan/live-set-agent/backend/internal/auth"
)

// A camera is a network camera someone has added to their own account. The server only remembers
// its name and address; the browser connects to it directly, so the picture never passes through here.
type camera struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"created_at"`
}

const camerasPerUser = 10

func (s *Server) cameras(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	list := []camera{}
	err := s.DB.WithUser(ctx, auth.UserID(ctx), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id::text, name_enc, url_enc, created_at from cameras order by created_at`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var one camera
			var name, address []byte
			if err := rows.Scan(&one.ID, &name, &address, &one.CreatedAt); err != nil {
				return err
			}
			if one.Name, err = s.Box.OpenString("cameras.name", name); err != nil {
				return err
			}
			if one.URL, err = s.Box.OpenString("cameras.url", address); err != nil {
				return err
			}
			list = append(list, one)
		}
		return rows.Err()
	})
	if err != nil {
		broken(w, r, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"cameras": list})
}

var errTooMany = errors.New("too many cameras")

func (s *Server) addCamera(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if !read(w, r, 4<<10, &body) {
		return
	}
	name, address := clip(body.Name, 60), clip(body.URL, 500)
	parsed, err := url.Parse(address)
	if name == "" || err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		fail(w, http.StatusBadRequest, "Give the camera a name and a stream address that starts with http:// or https://.")
		return
	}
	if parsed.User != nil {
		// A password in the address would be stored here and sent by the browser. It belongs in the
		// bridge's own settings, on the owner's machine.
		fail(w, http.StatusBadRequest, "Leave the username and password out of the address; keep them in the camera bridge's settings.")
		return
	}
	sealedName, err := s.Box.SealString("cameras.name", name)
	if err != nil {
		broken(w, r, err)
		return
	}
	sealedURL, err := s.Box.SealString("cameras.url", address)
	if err != nil {
		broken(w, r, err)
		return
	}
	added := camera{Name: name, URL: address}
	err = s.DB.WithUser(ctx, auth.UserID(ctx), func(tx pgx.Tx) error {
		var count int
		if err := tx.QueryRow(ctx, `select count(*) from cameras`).Scan(&count); err != nil {
			return err
		}
		if count >= camerasPerUser {
			return errTooMany
		}
		return tx.QueryRow(ctx, `insert into cameras (user_id, name_enc, url_enc) values (app_user_id(), $1, $2) returning id::text, created_at`,
			sealedName, sealedURL).Scan(&added.ID, &added.CreatedAt)
	})
	if errors.Is(err, errTooMany) {
		fail(w, http.StatusConflict, "That is the most cameras one account can hold. Remove one first.")
		return
	}
	if err != nil {
		broken(w, r, err)
		return
	}
	reply(w, http.StatusCreated, added)
}

func (s *Server) removeCamera(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	err := s.DB.WithUser(ctx, auth.UserID(ctx), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `delete from cameras where id = $1::uuid`, r.PathValue("id"))
		if err == nil && tag.RowsAffected() == 0 {
			return errNotFound
		}
		return err
	})
	if errors.Is(err, errNotFound) {
		fail(w, http.StatusNotFound, "That camera is not on your account.")
		return
	}
	if err != nil {
		broken(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
