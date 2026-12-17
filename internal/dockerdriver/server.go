package dockerdriver

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
)

const contentType = "application/vnd.docker.plugins.v1+json"

type startRequest struct {
	File string
	Info Info
}

type stopRequest struct {
	File string
}

type errResponse struct {
	Err string
}

// Handler serves the plugin API Docker calls over the plugin socket.
func (d *Driver) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/Plugin.Activate", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string][]string{"Implements": {"LogDriver"}})
	})
	mux.HandleFunc("/LogDriver.StartLogging", func(w http.ResponseWriter, r *http.Request) {
		var req startRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			reply(w, errResponse{Err: err.Error()})
			return
		}
		res := errResponse{}
		if err := d.StartLogging(req.File, req.Info); err != nil {
			res.Err = err.Error()
		}
		reply(w, res)
	})
	mux.HandleFunc("/LogDriver.StopLogging", func(w http.ResponseWriter, r *http.Request) {
		var req stopRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			reply(w, errResponse{Err: err.Error()})
			return
		}
		d.StopLogging(req.File)
		reply(w, errResponse{})
	})
	mux.HandleFunc("/LogDriver.Capabilities", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]map[string]bool{"Cap": {"ReadLogs": false}})
	})
	return mux
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", contentType)
	_ = json.NewEncoder(w).Encode(v)
}

// ListenUnix opens the plugin socket, replacing a stale one.
func ListenUnix(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	_ = os.Remove(path)
	return net.Listen("unix", path)
}
