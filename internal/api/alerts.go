package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/alert"
	"github.com/jvoss/bgpexplorer/internal/auth"
	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/search"
)

const maxRules = 200

func (s *Server) registerAlerts(api huma.API) {
	const tag = "Alerts"
	add(api, auth.Viewer, http.MethodGet, "/alerts/rules", "alert-rules", "List alert rules with their delivery state", tag, func(ctx context.Context, _ *empty) (*out[list[metastore.AlertRule]], error) {
		rs, err := s.meta.AlertRules(ctx)
		return items(rs), s.failure(ctx, err)
	})
	add(api, auth.Operator, http.MethodPost, "/alerts/rules", "create-alert-rule", "Add an alert rule", tag, func(ctx context.Context, in *RuleBody) (*out[metastore.AlertRule], error) {
		rs, err := s.meta.AlertRules(ctx)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		if len(rs) >= maxRules {
			return nil, huma.Error422UnprocessableEntity("There are already 200 rules. Delete one first.")
		}
		return s.saveRule(ctx, 0, &in.Body)
	})
	add(api, auth.Operator, http.MethodPut, "/alerts/rules/{id}", "update-alert-rule", "Change an alert rule", tag, func(ctx context.Context, in *struct {
		IDInput
		RuleBody
	}) (*out[metastore.AlertRule], error) {
		return s.saveRule(ctx, in.ID, &in.Body)
	})
	add(api, auth.Operator, http.MethodDelete, "/alerts/rules/{id}", "delete-alert-rule", "Delete an alert rule. What it opened at a destination that keeps track is closed there", tag, func(ctx context.Context, in *struct {
		IDInput
		Clear bool `query:"clear" doc:"Also clear its alerts from the log"`
	}) (*empty, error) {
		return s.deleted(ctx, "alert.rule.delete", in.ID, s.meta.DeleteAlertRule(ctx, in.ID, in.Clear))
	})
	add(api, auth.Viewer, http.MethodGet, "/alerts/destinations", "alert-destinations", "List alert destinations", tag, func(ctx context.Context, _ *empty) (*out[list[metastore.AlertDestination]], error) {
		ds, err := s.meta.AlertDestinations(ctx)
		return items(ds), s.failure(ctx, err)
	})
	add(api, auth.Viewer, http.MethodGet, "/alerts/log", "alert-log", "List alerts that rules raised, newest first", tag, func(ctx context.Context, in *struct {
		Rule   int64 `query:"rule" minimum:"0" doc:"Only those of the rule with this ID, which may be deleted"`
		Before int64 `query:"before" minimum:"0" doc:"Continue below this ID"`
		Limit  int   `query:"limit" default:"100" minimum:"1" maximum:"500"`
	}) (*out[list[metastore.AlertLogEntry]], error) {
		es, err := s.meta.AlertLog(ctx, in.Rule, in.Before, in.Limit)
		return items(es), s.failure(ctx, err)
	})
	add(api, auth.Viewer, http.MethodGet, "/alerts/log/{id}/alike", "alert-log-alike", "List the alerts that one entry of the log stands for", tag, func(ctx context.Context, in *IDInput) (*out[list[metastore.AlertLogEntry]], error) {
		es, err := s.meta.AlertsLike(ctx, in.ID, 1000)
		return items(es), s.failure(ctx, err)
	})
	add(api, auth.Operator, http.MethodDelete, "/alerts/log", "clear-alerts", "Clear alerts from the log for everybody. Destinations are not told", tag, func(ctx context.Context, in *struct {
		Until int64 `query:"until" required:"true" minimum:"1" doc:"The ID of the newest alert to clear. Later ones stay"`
		Rule  int64 `query:"rule" minimum:"0" doc:"Only those of the rule with this ID, which may be deleted"`
	}) (*out[cleared], error) {
		n, err := s.meta.ClearAlerts(ctx, in.Rule, in.Until)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "alert.log.clear", "", map[string]any{"rule": in.Rule, "until": in.Until, "alerts": n})
		return &out[cleared]{cleared{n}}, nil
	})
	add(api, auth.Operator, http.MethodDelete, "/alerts/log/{id}", "clear-alert", "Clear one entry of the log with all alerts that it stands for", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		return s.deleted(ctx, "alert.log.clear", in.ID, s.meta.ClearAlertsLike(ctx, in.ID))
	})
	// Destinations decide where data leaves the system, so only
	// administrators add them.
	add(api, auth.Admin, http.MethodPost, "/alerts/destinations", "create-alert-destination", "Add a webhook or Kafka topic", tag, s.createDestination)
	add(api, auth.Admin, http.MethodDelete, "/alerts/destinations/{id}", "delete-alert-destination", "Delete an alert destination", tag, func(ctx context.Context, in *IDInput) (*empty, error) {
		return s.deleted(ctx, "alert.destination.delete", in.ID, s.meta.DeleteAlertDestination(ctx, in.ID))
	})
	add(api, auth.Admin, http.MethodPost, "/alerts/destinations/{id}/test", "test-alert-destination", "Send a test alert", tag, s.testDestination)
}

type cleared struct {
	Cleared int64 `json:"cleared"`
}

func (s *Server) deleted(ctx context.Context, action string, id int64, err error) (*empty, error) {
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, action, formatID(id), nil)
	return &empty{}, nil
}

// RuleInput is the editable part of an alert rule.
type RuleInput struct {
	Name          string             `json:"name" minLength:"1" maxLength:"100"`
	Enabled       bool               `json:"enabled"`
	Source        string             `json:"source" enum:"anomaly,session,route"`
	Selector      metastore.Selector `json:"selector"`
	DestinationID *int64             `json:"destination_id,omitempty" minimum:"1" doc:"Without one, alerts show in the web interface only"`
}

// RuleBody carries an alert rule.
type RuleBody struct {
	Body RuleInput
}

func (s *Server) saveRule(ctx context.Context, id int64, in *RuleInput) (*out[metastore.AlertRule], error) {
	r := metastore.AlertRule{ID: id, Name: in.Name, Enabled: in.Enabled, Source: in.Source, Selector: in.Selector, DestinationID: in.DestinationID, CreatedBy: caller(ctx).Name}
	err := alert.CheckRule(&r, search.Catalog(ctx, s.meta))
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	saved, err := s.meta.SaveAlertRule(ctx, &r)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "alert.rule.save", saved.Name, map[string]any{"enabled": saved.Enabled, "source": saved.Source, "destination_id": saved.DestinationID})
	return &out[metastore.AlertRule]{saved}, nil
}

type newDestination struct {
	Destination metastore.AlertDestination `json:"destination"`
	Secret      string                     `json:"secret,omitempty" doc:"Signs webhooks. Shown once"`
}

func (s *Server) createDestination(ctx context.Context, in *struct {
	Body struct {
		Name   string `json:"name" minLength:"1" maxLength:"100"`
		Kind   string `json:"kind" enum:"webhook,kafka"`
		URL    string `json:"url,omitempty" maxLength:"2000" doc:"For webhooks. pagerduty needs none"`
		Format string `json:"format,omitempty" enum:"json,slack,teams,discord,alertmanager,alerta,pagerduty" doc:"For webhooks. slack also suits Mattermost. alertmanager and alerta take the address of the server or API"`
		Token  string `json:"token,omitempty" maxLength:"500" doc:"For json and alertmanager a bearer token, for alerta an API key, for pagerduty the integration key. It cannot be read back"`
		Topic  string `json:"topic,omitempty" maxLength:"249" doc:"For Kafka"`
	}
}) (*out[newDestination], error) {
	t := &alert.Target{URL: in.Body.URL, Format: in.Body.Format, Token: in.Body.Token}
	if in.Body.Kind == alert.Kafka {
		if !s.sender.HasKafka() {
			return nil, s.failure(ctx, alert.ErrNoKafka)
		}
		t = &alert.Target{Topic: in.Body.Topic}
	}
	summary, err := t.Check(in.Body.Kind)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	if in.Body.Kind == alert.Webhook && t.Format == alert.FormatJSON {
		t.Secret = alert.NewSecret()
	}
	sealed, err := s.box.Seal(in.Body.Name, t)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	d, err := s.meta.CreateAlertDestination(ctx, &metastore.AlertDestination{Name: in.Body.Name, Kind: in.Body.Kind, Summary: summary, Config: sealed})
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "alert.destination.create", d.Name, map[string]any{"kind": d.Kind, "summary": summary})
	return &out[newDestination]{newDestination{d, t.Secret}}, nil
}

type testResult struct {
	Delivered bool   `json:"delivered"`
	Error     string `json:"error,omitempty"`
}

func (s *Server) testDestination(ctx context.Context, in *IDInput) (*out[testResult], error) {
	d, err := s.meta.AlertDestination(ctx, in.ID)
	if err != nil {
		return nil, s.failure(ctx, err)
	}
	s.audit(ctx, "alert.destination.test", d.Name, nil)
	err = alert.Test(ctx, s.box, s.sender, &d)
	if errors.Is(err, alert.ErrNoKey) || errors.Is(err, alert.ErrNoKafka) {
		return nil, s.failure(ctx, err)
	}
	if err != nil {
		return &out[testResult]{testResult{Error: err.Error()}}, nil //nolint:nilerr // the failure is the result
	}
	return &out[testResult]{testResult{Delivered: true}}, nil
}
