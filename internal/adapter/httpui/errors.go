package httpui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/smb"
)

// apiError is the one error shape every endpoint returns.
//
// Code is stable and machine-readable; Message is for the user. The UI branches
// on Code alone, so wording can change without breaking it.
type apiError struct {
	Code       string `json:"error"`
	Message    string `json:"message"`
	Connection string `json:"connection,omitempty"`
	JobID      string `json:"job_id,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, apiError{Code: code, Message: msg})
}

// writeFail maps an error to the right status and code.
//
// The mapping mirrors the CLI's exit codes: the two adapters must not disagree
// about whether a given failure is the user's fault, a missing credential, or a
// real error, because the same person reads both.
func writeFail(w http.ResponseWriter, err error) {
	var pw ErrPasswordRequired
	if errors.As(err, &pw) {
		writeJSON(w, http.StatusUnauthorized, apiError{
			Code:       "password_required",
			Message:    "a password is needed for connection " + pw.Connection,
			Connection: pw.Connection,
		})
		return
	}
	var busy ErrBusy
	if errors.As(err, &busy) {
		writeJSON(w, http.StatusConflict, apiError{
			Code: "busy", Message: err.Error(), JobID: busy.JobID,
		})
		return
	}
	var br badRequest
	if errors.As(err, &br) {
		writeErr(w, http.StatusBadRequest, "bad_request", br.msg)
		return
	}
	switch {
	case errors.Is(err, core.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, core.ErrUnsafePath):
		writeErr(w, http.StatusBadRequest, "unsafe_path", err.Error())
	case errors.Is(err, context.Canceled), errors.Is(err, core.ErrCancelled):
		writeErr(w, 499, "cancelled", "cancelled")
	case errors.Is(err, core.ErrVolumeOffline):
		writeErr(w, http.StatusConflict, "volume_offline", err.Error())
	case smb.IsAuthError(err):
		writeErr(w, http.StatusUnauthorized, "auth_failed", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "error", err.Error())
	}
}

// decode reads a JSON body, capped so a stray large upload cannot exhaust
// memory on a server that is, after all, listening on a port.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return false
	}
	return true
}

// badRequest marks an error as the caller's fault so writeFail reports 400
// rather than a server error.
type badRequest struct{ msg string }

func (b badRequest) Error() string { return b.msg }

func errBadRequest(msg string) error { return badRequest{msg} }

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }
