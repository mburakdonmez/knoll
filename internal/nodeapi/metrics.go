package nodeapi

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

func (a *api) metricsRoutes(mux *http.ServeMux) {
	mux.Handle("/api/v1/metrics/current", methods{http.MethodGet: a.metricsCurrent})
	mux.Handle("/api/v1/metrics/node", methods{http.MethodGet: a.metricsNode})
	mux.Handle("/api/v1/metrics/dens/{id}", methods{http.MethodGet: a.metricsDen})
	mux.Handle("/api/v1/metrics/dens/{id}/processes", methods{http.MethodGet: a.metricsProcesses})
}

func (a *api) metricsCurrent(w http.ResponseWriter, req *http.Request) {
	cur, err := a.r.MetricsCurrent(req.Context())
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, cur)
}

func (a *api) metricsNode(w http.ResponseWriter, req *http.Request) {
	a.metricsHistory(w, req, "")
}

func (a *api) metricsDen(w http.ResponseWriter, req *http.Request) {
	a.metricsHistory(w, req, req.PathValue("id"))
}

func (a *api) metricsHistory(w http.ResponseWriter, req *http.Request, id string) {
	q, err := historyQuery(req.URL.Query())
	if err != nil {
		a.fail(w, req, err)
		return
	}
	h, err := a.r.MetricsHistory(req.Context(), id, q)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, h)
}

// historyQuery reads from and to (RFC 3339 or unix seconds) and step (seconds).
func historyQuery(v url.Values) (runner.HistoryQuery, error) {
	var q runner.HistoryQuery
	var err error
	if q.From, err = timeParam(v, "from"); err != nil {
		return q, err
	}
	if q.To, err = timeParam(v, "to"); err != nil {
		return q, err
	}
	if s := v.Get("step"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return q, &runner.Error{Code: model.ErrBadRequest, Message: "step must be a positive number of seconds"}
		}
		q.Step = n
	}
	return q, nil
}

func timeParam(v url.Values, name string) (time.Time, error) {
	s := v.Get(name)
	if s == "" {
		return time.Time{}, nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		return time.Unix(n, 0).UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, &runner.Error{Code: model.ErrBadRequest, Message: name + " must be an RFC 3339 time or unix seconds"}
	}
	return t, nil
}

func (a *api) metricsProcesses(w http.ResponseWriter, req *http.Request) {
	limit := 0
	if s := req.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "limit must be a positive number")
			return
		}
		limit = n
	}
	list, err := a.r.Processes(req.Context(), req.PathValue("id"), limit)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}
