package gateway

import (
	"encoding/json/v2"
	"net/http"
)

// problem is a refusal or failure, in the shape clients of this API expect errors in. Its
// text is written here or scrubbed, so it can be shown to the workload.
type problem struct {
	status  int
	code    string
	message string
	// detail is for the log. It never holds anything the client sent.
	detail string
}

func refuse(status int, code, message string) *problem {
	return &problem{status: status, code: code, message: message}
}

func badRequest(code, message string) *problem {
	return refuse(http.StatusBadRequest, code, message)
}

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code"`
}

func (p *problem) write(w http.ResponseWriter) {
	writeJSON(w, p.status, errorBody{errorDetail{Message: p.message, Type: p.code, Code: p.code}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(body) //nolint:gosec // JSON, and nosniff keeps browsers from guessing
}
