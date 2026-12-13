package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"offload.dev/offload/internal/model"
)

// Each poll uses the existing one-request-per-connection protocol. Keep SSH
// diagnostics off the active screen and cancel any pending read on exit.
func (o *options) jobs(ctx context.Context) ([]model.Job, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var diagnostics bytes.Buffer
	s, err := o.connectContext(ctx, &diagnostics, false)
	if err != nil {
		if diagnostics.Len() > 0 {
			return nil, fmt.Errorf("%w\n%s", err, diagnostics.String())
		}
		return nil, err
	}
	defer s.close()
	if err = s.Send(model.Request{Op: "jobs"}); err != nil {
		return nil, err
	}
	var event model.Event
	if err = s.Read(&event); err != nil {
		return nil, err
	}
	if event.Kind == "error" {
		return nil, errors.New(event.Text)
	}
	if event.Kind != "done" {
		return nil, errors.New("unexpected jobs response")
	}
	var jobs []model.Job
	err = json.Unmarshal(event.Data, &jobs)
	return jobs, err
}
