// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/skyoo2003/acor/pkg/acor"
)

const (
	defaultReadHeaderTimeout = 5 * time.Second
	// defaultReadTimeout covers the body too. Without it a client that sends one byte
	// at a time holds a goroutine forever.
	defaultReadTimeout = 15 * time.Second
	// defaultWriteTimeout starts with the body, so it leaves at least 15 seconds after
	// a slow upload to search and respond. Without it a client that never reads its
	// response holds the connection forever.
	defaultWriteTimeout = 30 * time.Second
)

type Service interface {
	Add(string) (int, error)
	Remove(string) (int, error)
	Find(string) ([]string, error)
	FindIndex(string) (map[string][]int, error)
	Suggest(string) ([]string, error)
	SuggestIndex(string) (map[string][]int, error)
	Flush() error
	Info() (*acor.AhoCorasickInfo, error)
}

type API struct {
	service Service
}

type KeywordRequest struct {
	Keyword string `json:"keyword"`
}

type InputRequest struct {
	Input string `json:"input"`
}

type EmptyRequest struct{}

type CountResponse struct {
	Count int `json:"count"`
}

type MatchesResponse struct {
	Matches []string `json:"matches"`
}

type MatchIndexesResponse struct {
	Matches map[string][]int `json:"matches"`
}

type InfoResponse struct {
	Keywords int `json:"keywords"`
	Nodes    int `json:"nodes"`
}

type StatusResponse struct {
	Status string `json:"status"`
}

type ErrorResponse struct {
	Error string `json:"error"`
}

func NewAPI(service Service) *API {
	return &API{service: service}
}

func NewHTTPHandler(service Service) http.Handler {
	api := NewAPI(service)
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", api.handleHealth)
	mux.HandleFunc("/v1/add", api.handleAdd)
	mux.HandleFunc("/v1/remove", api.handleRemove)
	mux.HandleFunc("/v1/find", api.handleFind)
	mux.HandleFunc("/v1/find-index", api.handleFindIndex)
	mux.HandleFunc("/v1/suggest", api.handleSuggest)
	mux.HandleFunc("/v1/suggest-index", api.handleSuggestIndex)
	mux.HandleFunc("/v1/info", api.handleInfo)
	mux.HandleFunc("/v1/flush", api.handleFlush)
	return mux
}

func NewHTTPServer(addr string, service Service) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           NewHTTPHandler(service),
		ReadHeaderTimeout: defaultReadHeaderTimeout,
		ReadTimeout:       defaultReadTimeout,
		WriteTimeout:      defaultWriteTimeout,
	}
}

func (api *API) Add(_ context.Context, req *KeywordRequest) (*CountResponse, error) {
	if req == nil {
		req = &KeywordRequest{}
	}
	count, err := addService(api.service, req.Keyword)
	if err != nil {
		return nil, err
	}
	return &CountResponse{Count: count}, nil
}

func (api *API) Remove(_ context.Context, req *KeywordRequest) (*CountResponse, error) {
	if req == nil {
		req = &KeywordRequest{}
	}
	count, err := api.service.Remove(req.Keyword)
	if err != nil {
		return nil, err
	}
	return &CountResponse{Count: count}, nil
}

func (api *API) Find(ctx context.Context, req *InputRequest) (*MatchesResponse, error) {
	if req == nil {
		req = &InputRequest{}
	}
	matches, err := findService(ctx, api.service, req.Input)
	if err != nil {
		return nil, err
	}
	return &MatchesResponse{Matches: matches}, nil
}

func (api *API) FindIndex(ctx context.Context, req *InputRequest) (*MatchIndexesResponse, error) {
	if req == nil {
		req = &InputRequest{}
	}
	matches, err := findIndexService(ctx, api.service, req.Input)
	if err != nil {
		return nil, err
	}
	return &MatchIndexesResponse{Matches: matches}, nil
}

func (api *API) Suggest(_ context.Context, req *InputRequest) (*MatchesResponse, error) {
	if req == nil {
		req = &InputRequest{}
	}
	matches, err := api.service.Suggest(req.Input)
	if err != nil {
		return nil, err
	}
	return &MatchesResponse{Matches: matches}, nil
}

func (api *API) SuggestIndex(_ context.Context, req *InputRequest) (*MatchIndexesResponse, error) {
	if req == nil {
		req = &InputRequest{}
	}
	matches, err := api.service.SuggestIndex(req.Input)
	if err != nil {
		return nil, err
	}
	return &MatchIndexesResponse{Matches: matches}, nil
}

func (api *API) Info(_ context.Context, _ *EmptyRequest) (*InfoResponse, error) {
	info, err := api.service.Info()
	if err != nil {
		return nil, err
	}
	return &InfoResponse{Keywords: info.Keywords, Nodes: info.Nodes}, nil
}

func (api *API) Flush(_ context.Context, _ *EmptyRequest) (*StatusResponse, error) {
	if err := api.service.Flush(); err != nil {
		return nil, err
	}
	return &StatusResponse{Status: "ok"}, nil
}

func (api *API) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w)
		return
	}
	writeJSON(w, http.StatusOK, &StatusResponse{Status: "ok"})
}

func (api *API) handleAdd(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeKeywordRequest(w, r)
	if !ok {
		return
	}
	resp, err := api.Add(r.Context(), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (api *API) handleRemove(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeKeywordRequest(w, r)
	if !ok {
		return
	}
	resp, err := api.Remove(r.Context(), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (api *API) handleFind(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeInputRequest(w, r)
	if !ok {
		return
	}
	resp, err := api.Find(r.Context(), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (api *API) handleFindIndex(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeInputRequest(w, r)
	if !ok {
		return
	}
	resp, err := api.FindIndex(r.Context(), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (api *API) handleSuggest(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeInputRequest(w, r)
	if !ok {
		return
	}
	resp, err := api.Suggest(r.Context(), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (api *API) handleSuggestIndex(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeInputRequest(w, r)
	if !ok {
		return
	}
	resp, err := api.SuggestIndex(r.Context(), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (api *API) handleInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w)
		return
	}
	resp, err := api.Info(r.Context(), &EmptyRequest{})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (api *API) handleFlush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return
	}
	resp, err := api.Flush(r.Context(), &EmptyRequest{})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

const maxRequestBodyBytes = 1 << 20 // 1MB

func decodeRequest(w http.ResponseWriter, r *http.Request, v interface{}) bool {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	defer func() { _ = r.Body.Close() }()

	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		writeDecodeError(w, err, err.Error())
		return false
	}
	if err := dec.Decode(new(interface{})); !errors.Is(err, io.EOF) {
		writeDecodeError(w, err, "request body must contain only a single JSON value")
		return false
	}
	return true
}

// writeDecodeError reports err as 413 when the body size cap is what tripped, and
// as 400 carrying fallback otherwise. Either decode in decodeRequest can hit the
// cap, so both route through here.
func writeDecodeError(w http.ResponseWriter, err error, fallback string) {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		writeJSON(w, http.StatusRequestEntityTooLarge,
			&ErrorResponse{Error: fmt.Sprintf("request body must not be larger than %d bytes", mbe.Limit)})
		return
	}
	writeJSON(w, http.StatusBadRequest, &ErrorResponse{Error: fallback})
}

func decodeKeywordRequest(w http.ResponseWriter, r *http.Request) (*KeywordRequest, bool) {
	var req KeywordRequest
	if !decodeRequest(w, r, &req) {
		return nil, false
	}
	return &req, true
}

func decodeInputRequest(w http.ResponseWriter, r *http.Request) (*InputRequest, bool) {
	var req InputRequest
	if !decodeRequest(w, r, &req) {
		return nil, false
	}
	return &req, true
}

func writeMethodNotAllowed(w http.ResponseWriter) {
	writeJSON(w, http.StatusMethodNotAllowed, &ErrorResponse{Error: "method not allowed"})
}

func writeServiceError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	if invalidRequest(err) {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, &ErrorResponse{Error: err.Error()})
}

func writeJSON(w http.ResponseWriter, statusCode int, value interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(value)
}
