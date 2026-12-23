package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"orchestrator/controller"
	"orchestrator/model"
)

const (
	maxSpecBytes   = 1 << 20
	maxReportBytes = 4 << 20
)

type Server struct {
	controller *controller.Controller
	token      string
	logger     *slog.Logger
	mux        *http.ServeMux
}

func New(controller *controller.Controller, token string, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}

	server := &Server{controller: controller, token: token, logger: logger, mux: http.NewServeMux()}

	server.handle("POST /applications/{name}", server.applyApplication)
	server.handle("GET /applications", server.listApplications)
	server.handle("GET /applications/{name}", server.getApplication)
	server.handle("DELETE /applications/{name}", server.deleteApplication)
	server.handle("GET /instances", server.listInstances)
	server.handle("GET /instances/{id}", server.getInstance)
	server.handle("GET /nodes", server.listNodes)
	server.handle("POST /nodes/{id}/register", server.registerNode)
	server.handle("POST /nodes/{id}/poll", server.pollNode)
	server.handle("GET /events", server.listEvents)

	server.mux.HandleFunc("GET /health", func(writer http.ResponseWriter, _ *http.Request) {
		writeJSON(writer, http.StatusOK, map[string]string{"status": "ok"})
	})

	return server.mux
}

func (server *Server) handle(pattern string, handler http.HandlerFunc) {
	server.mux.Handle(pattern, server.authenticate(handler))
}

func (server *Server) authenticate(next http.Handler) http.Handler {
	want := []byte(server.token)

	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		got := request.Header.Get("X-Auth-Token")

		if bearer, found := strings.CutPrefix(request.Header.Get("Authorization"), "Bearer "); found {
			got = bearer
		}

		if len(want) == 0 || subtle.ConstantTimeCompare([]byte(got), want) != 1 {
			writeError(writer, http.StatusUnauthorized, model.ErrCodeUnauthorized, "missing or invalid token")

			return
		}

		next.ServeHTTP(writer, request)
	})
}

func (server *Server) applyApplication(writer http.ResponseWriter, request *http.Request) {
	name := request.PathValue("name")

	body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, maxSpecBytes))
	if err != nil {
		writeError(writer, http.StatusBadRequest, model.ErrCodeInvalid, "read body: "+err.Error())

		return
	}

	var specification model.Application

	decoder := yaml.NewDecoder(bytes.NewReader(body))
	decoder.KnownFields(true)

	if err := decoder.Decode(&specification); err != nil {
		writeError(writer, http.StatusBadRequest, model.ErrCodeInvalid, "parse specification: "+err.Error())

		return
	}

	if specification.Name != "" && specification.Name != name {
		writeError(writer, http.StatusBadRequest, model.ErrCodeInvalid,
			fmt.Sprintf("name in file (%q) does not match name in URL (%q)", specification.Name, name))

		return
	}

	specification.Name = name

	application, result, err := server.controller.ApplyApplication(specification)
	if err != nil {
		server.fail(writer, err)

		return
	}

	status := http.StatusOK
	if result == controller.ResultCreated {
		status = http.StatusCreated
	}

	writeJSON(writer, status, model.ApplyResponse{Result: string(result), Application: application})
}

func (server *Server) listApplications(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, http.StatusOK, server.controller.ListApplications())
}

func (server *Server) getApplication(writer http.ResponseWriter, request *http.Request) {
	application, err := server.controller.GetApplication(request.PathValue("name"))
	if err != nil {
		server.fail(writer, err)

		return
	}

	writeJSON(writer, http.StatusOK, application)
}

func (server *Server) deleteApplication(writer http.ResponseWriter, request *http.Request) {
	name := request.PathValue("name")

	if err := server.controller.DeleteApplication(name); err != nil {
		server.fail(writer, err)

		return
	}

	writeJSON(writer, http.StatusAccepted, map[string]string{"result": "deleted", "name": name})
}

func (server *Server) listInstances(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, http.StatusOK, server.controller.ListInstances())
}

func (server *Server) getInstance(writer http.ResponseWriter, request *http.Request) {
	instance, err := server.controller.GetInstance(request.PathValue("id"))
	if err != nil {
		server.fail(writer, err)

		return
	}

	writeJSON(writer, http.StatusOK, instance)
}

func (server *Server) listNodes(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, http.StatusOK, server.controller.ListNodes())
}

func (server *Server) listEvents(writer http.ResponseWriter, request *http.Request) {
	limit := 100

	if value := request.URL.Query().Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed <= 0 {
			writeError(writer, http.StatusBadRequest, model.ErrCodeInvalid, "limit must be a positive integer")

			return
		}

		limit = min(parsed, 5000)
	}

	events, err := server.controller.Events(limit)
	if err != nil {
		server.fail(writer, err)

		return
	}

	writeJSON(writer, http.StatusOK, events)
}

func (server *Server) registerNode(writer http.ResponseWriter, request *http.Request) {
	var registerRequest model.RegisterRequest

	if !decodeJSON(writer, request, maxReportBytes, &registerRequest) {
		return
	}

	node, err := server.controller.RegisterNode(request.PathValue("id"), registerRequest)
	if err != nil {
		server.fail(writer, err)

		return
	}

	writeJSON(writer, http.StatusOK, node)
}

func (server *Server) pollNode(writer http.ResponseWriter, request *http.Request) {
	var pollRequest model.PollRequest

	if !decodeJSON(writer, request, maxReportBytes, &pollRequest) {
		return
	}

	wait := request.URL.Query().Get("wait") != "false"

	response, err := server.controller.Poll(request.Context(), request.PathValue("id"), pollRequest, wait)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}

		server.fail(writer, err)

		return
	}

	writeJSON(writer, http.StatusOK, response)
}

func (server *Server) fail(writer http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, controller.ErrNotFound):
		writeError(writer, http.StatusNotFound, model.ErrCodeNotFound, err.Error())

	case errors.Is(err, controller.ErrUnknownNode):
		writeError(writer, http.StatusNotFound, model.ErrCodeUnknownNode, "node is not registered")

	case errors.Is(err, controller.ErrInvalid):
		writeError(writer, http.StatusUnprocessableEntity, model.ErrCodeInvalid, err.Error())

	default:
		server.logger.Error("request failed", "err", err)
		writeError(writer, http.StatusInternalServerError, "", "internal error")
	}
}

func decodeJSON(writer http.ResponseWriter, request *http.Request, limit int64, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, limit))

	if err := decoder.Decode(target); err != nil {
		writeError(writer, http.StatusBadRequest, model.ErrCodeInvalid, "decode request: "+err.Error())

		return false
	}

	return true
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)

	_ = json.NewEncoder(writer).Encode(value)
}

func writeError(writer http.ResponseWriter, status int, code, message string) {
	writeJSON(writer, status, model.ErrorResponse{Error: message, Code: code})
}
