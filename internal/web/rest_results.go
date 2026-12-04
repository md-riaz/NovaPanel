package web

import (
	"encoding/json"
	"errors"
	"net/http"

	"novapanel/internal/id"
)

type restJob struct {
	ID     string `json:"id"`
	Verb   string `json:"verb"`
	Status string `json:"status"`
}

type rpcJobView struct {
	ID       string          `json:"id"`
	Verb     string          `json:"verb"`
	State    string          `json:"state"`
	Step     string          `json:"step"`
	Progress float64         `json:"progress"`
	Result   json.RawMessage `json:"result"`
	Code     string          `json:"code"`
	Events   []struct {
		TS  int64  `json:"ts"`
		Msg string `json:"msg"`
	} `json:"events"`
}

var errRESTReply = errors.New("invalid REST agent reply")

func decodeRESTReply(data any, out any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (j rpcJobView) summary() (restJob, error) {
	status := j.State
	switch status {
	case "done":
		status = "succeeded"
	case "queued", "running", "failed":
	default:
		return restJob{}, errRESTReply
	}
	if !id.Valid(j.ID) || j.Verb == "" {
		return restJob{}, errRESTReply
	}
	return restJob{ID: j.ID, Verb: j.Verb, Status: status}, nil
}

func restResult(verb string, data any) (int, any, error) {
	switch verb {
	case "site.create", "site.update", "site.delete":
		var accepted struct {
			Job rpcJobView `json:"job"`
		}
		if err := decodeRESTReply(data, &accepted); err != nil {
			return 0, nil, err
		}
		job, err := accepted.Job.summary()
		// The canonical PHP-only site.update delegates to a php.set job.
		if err != nil || (job.Verb != verb && !(verb == "site.update" && job.Verb == "php.set")) {
			return 0, nil, errRESTReply
		}
		link := "/v1/jobs/" + job.ID
		return http.StatusAccepted, map[string]any{"job": job, "links": map[string]string{"job": link}}, nil
	case "job.list":
		var listed struct {
			Jobs []rpcJobView `json:"jobs"`
			Next string       `json:"next"`
		}
		if err := decodeRESTReply(data, &listed); err != nil {
			return 0, nil, err
		}
		result := struct {
			Jobs []restJob `json:"jobs"`
			Next string    `json:"next,omitempty"`
		}{Jobs: make([]restJob, 0, len(listed.Jobs)), Next: listed.Next}
		for _, row := range listed.Jobs {
			job, err := row.summary()
			if err != nil {
				return 0, nil, err
			}
			result.Jobs = append(result.Jobs, job)
		}
		return http.StatusOK, result, nil
	case "job.status":
		var row rpcJobView
		if err := decodeRESTReply(data, &row); err != nil {
			return 0, nil, err
		}
		job, err := row.summary()
		if err != nil {
			return 0, nil, err
		}
		result := map[string]any{"id": job.ID, "verb": job.Verb, "status": job.Status,
			"step": row.Step, "progress": row.Progress, "events": row.Events}
		if row.Result != nil {
			result["result"] = row.Result
		}
		if status := restStatuses[row.Code]; status != 0 {
			result["code"] = row.Code
			result["error"] = http.StatusText(status)
		}
		return http.StatusOK, result, nil
	case "site.list", "site.get":
		return http.StatusOK, data, nil
	default:
		return 0, nil, errRESTReply
	}
}
