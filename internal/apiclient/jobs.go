package apiclient

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Jobs returns the jobs of a node: running, then queued in run order, then finished newest first.
func (c *Client) Jobs(ctx context.Context, node string) ([]model.Job, error) {
	var out []model.Job
	if err := c.doJSON(ctx, http.MethodGet, nodePath(node)+"/jobs", nil, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// CancelJob cancels a queued or running job.
func (c *Client) CancelJob(ctx context.Context, node, id string) (model.Job, error) {
	var out model.Job
	err := c.doJSON(ctx, http.MethodDelete, nodePath(node)+"/jobs/"+url.PathEscape(id), nil, nil, &out)
	return out, err
}

// RetryJob queues a failed or canceled job again.
func (c *Client) RetryJob(ctx context.Context, node, id string) (model.Job, error) {
	var out model.Job
	err := c.doJSON(ctx, http.MethodPost, nodePath(node)+"/jobs/"+url.PathEscape(id)+"/retry", nil, nil, &out)
	return out, err
}

// JobEnded reports whether a job state is final: done, failed or canceled.
func JobEnded(state string) bool {
	return state == model.JobDone || state == model.JobFailed || state == model.JobCanceled
}

// WaitJobs polls the jobs of a node every interval until every job of ids
// ended. It returns those jobs in the order of ids; progress, when not nil,
// sees every poll. A job that is gone from the list is a not found error.
func (c *Client) WaitJobs(ctx context.Context, node string, ids []string, interval time.Duration, progress func([]model.Job)) ([]model.Job, error) {
	if interval <= 0 {
		interval = time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	var last []model.Job
	for {
		all, err := c.Jobs(ctx, node)
		if err != nil {
			return last, err
		}
		got, missing := PickJobs(all, ids)
		if missing != "" {
			return last, &Error{Status: 404, Code: model.ErrNotFound, Message: fmt.Sprintf("job %s not found on node %s", missing, node)}
		}
		last = got
		if progress != nil {
			progress(got)
		}
		ended := true
		for _, j := range got {
			ended = ended && JobEnded(j.State)
		}
		if ended {
			return got, nil
		}
		select {
		case <-ctx.Done():
			return got, ctx.Err()
		case <-t.C:
		}
	}
}

// PickJobs returns the jobs of ids from all, in the order of ids, and the first id that is not there.
func PickJobs(all []model.Job, ids []string) ([]model.Job, string) {
	byID := make(map[string]int, len(all))
	for i := range all {
		byID[all[i].ID] = i
	}
	out := make([]model.Job, 0, len(ids))
	for _, id := range ids {
		i, ok := byID[id]
		if !ok {
			return out, id
		}
		out = append(out, all[i])
	}
	return out, ""
}
