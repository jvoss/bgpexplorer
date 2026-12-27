package alert

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jvoss/bgpexplorer/internal/metastore"
	"github.com/jvoss/bgpexplorer/internal/routestore"
)

// Webhook formats.
const (
	FormatJSON         = "json"
	FormatSlack        = "slack" // Also understood by Mattermost and others.
	FormatTeams        = "teams"
	FormatDiscord      = "discord"
	FormatAlertmanager = "alertmanager"
	FormatAlerta       = "alerta"
	FormatPagerDuty    = "pagerduty"
)

const (
	service = "bgpexplorer"
	// pagerDutyURL takes events for every account.
	pagerDutyURL = "https://events.pagerduty.com/v2/enqueue"
	// Alertmanager forgets an alert that nobody repeats unless it is told how
	// long it lasts. Ours last until they are resolved.
	untilResolved = 30 * 24 * time.Hour
	momentary     = 10 * time.Minute // What has no end, such as a route change.
	maxLines      = 20
)

// format builds the requests that carry events to one kind of receiver.
type format struct {
	// path is appended to the URL unless it is there already.
	path string
	// auth writes the token for the Authorization header.
	auth string
	// single receivers take one event for each request.
	single bool
	// tracks receivers open and close alerts by themselves.
	tracks bool
	body   func(t *Target, events []Event) any
}

var formats = map[string]format{
	FormatJSON:  {auth: "Bearer ", body: func(_ *Target, es []Event) any { return map[string]any{"events": es} }},
	FormatSlack: {body: func(_ *Target, es []Event) any { return map[string]string{"text": lines(es, escapeSlack)} }},
	FormatDiscord: {body: func(_ *Target, es []Event) any {
		text := []rune(lines(es, func(s string) string { return s }))
		return map[string]any{"content": string(text[:min(len(text), 1900)]), "allowed_mentions": map[string]any{"parse": []string{}}}
	}},
	FormatTeams: {body: func(_ *Target, es []Event) any {
		card := map[string]any{"type": "AdaptiveCard", "version": "1.4", "$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
			"body": []any{map[string]any{"type": "TextBlock", "wrap": true, "text": strings.ReplaceAll(lines(es, escapeMarkdown), "\n", "\n\n")}}}
		return map[string]any{"type": "message", "attachments": []any{map[string]any{"contentType": "application/vnd.microsoft.card.adaptive", "content": card}}}
	}},
	FormatAlertmanager: {path: "/api/v2/alerts", auth: "Bearer ", tracks: true, body: func(_ *Target, es []Event) any {
		out := make([]any, 0, len(es))
		for i := range es {
			out = append(out, alertmanager(&es[i]))
			out = append(out, lesser(&es[i])...)
		}
		return out
	}},
	FormatAlerta:    {path: "/alert", auth: "Key ", single: true, tracks: true, body: func(_ *Target, es []Event) any { return alerta(&es[0]) }},
	FormatPagerDuty: {single: true, tracks: true, body: func(t *Target, es []Event) any { return pagerDuty(t, &es[0]) }},
}

func lines(es []Event, escape func(string) string) string {
	var b strings.Builder
	for i := range es {
		if i == maxLines {
			fmt.Fprintf(&b, "and %d more", len(es)-i)
			break
		}
		b.WriteString(escape(es[i].Title) + "\n")
	}
	return b.String()
}

// escapeSlack stops router names and the like from forming links or mentions.
func escapeSlack(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func escapeMarkdown(s string) string {
	return strings.NewReplacer("[", "\\[", "]", "\\]", "*", "\\*", "_", "\\_", "<", "&lt;").Replace(s)
}

// labels say what an event is about. They are equal when it starts and ends.
func (e *Event) labels() map[string]string {
	l := map[string]string{"alertname": e.name(), "service": service, "rule": e.Rule, "severity": e.Severity, "about": e.About}
	switch d := e.Data.(type) {
	case *metastore.Anomaly:
		l["family"], l["prefix"], l["rd"] = d.Family, d.NLRI, d.RD
	case *metastore.PeerEvent:
		l["router"], l["collector"] = d.RouterName, d.Collector
	case *Gone:
		l["router"] = d.RouterName
	case *routestore.Route:
		l["router"], l["family"], l["prefix"], l["rd"] = d.RouterName, d.Family, d.NLRI, d.RD
	}
	for k, v := range l {
		if v == "" {
			delete(l, k)
		}
	}
	return l
}

func (e *Event) name() string {
	if a, ok := e.Data.(*metastore.Anomaly); ok {
		return a.Kind
	}
	kind, _, _ := strings.Cut(e.Type, ".")
	return kind
}

func alertmanager(e *Event) any {
	ends := e.Time.Add(untilResolved)
	switch e.Status {
	case StatusResolved:
		ends = e.Time
	case StatusEvent:
		ends = e.Time.Add(momentary)
	}
	starts := e.Time
	if a, ok := e.Data.(*metastore.Anomaly); ok && a.FirstSeen.Before(starts) {
		starts = a.FirstSeen
	}
	return map[string]any{"labels": e.labels(), "annotations": map[string]string{"summary": e.Title}, "startsAt": starts, "endsAt": ends}
}

// lesser ends what an anomaly was before it got worse. The severity is a label,
// for routing, and to Alertmanager other labels are another alert.
func lesser(e *Event) []any {
	a, ok := e.Data.(*metastore.Anomaly)
	if !ok || a.Occurrences < 2 {
		return nil
	}
	var out []any
	for _, s := range severities[:max(0, slices.Index(severities, e.Severity))] {
		x := *e
		x.Severity, x.Status = s, StatusResolved
		out = append(out, alertmanager(&x))
	}
	return out
}

func alerta(e *Event) any {
	severity := map[string]string{"critical": "critical", "warning": "warning", "info": "informational"}[e.Severity]
	if e.Status == StatusResolved {
		severity = "normal"
	}
	return map[string]any{"resource": e.About, "event": e.name(), "environment": "Production", "service": []string{service}, "severity": severity,
		"text": e.Title, "origin": service, "type": "bgp", "createTime": e.Time.UTC().Format("2006-01-02T15:04:05.000Z"), "attributes": e.labels()}
}

func pagerDuty(t *Target, e *Event) any {
	if e.Status == StatusResolved {
		return map[string]any{"routing_key": t.Token, "event_action": "resolve", "dedup_key": e.dedup()}
	}
	text := []rune(e.Title)
	return map[string]any{"routing_key": t.Token, "event_action": "trigger", "dedup_key": e.dedup(), "payload": map[string]any{
		"summary": string(text[:min(len(text), 1000)]), "source": service, "severity": e.Severity, "timestamp": e.Time, "class": e.name(), "custom_details": e.labels(),
	}}
}

// dedup fits the 255 characters that PagerDuty takes.
func (e *Event) dedup() string { return digest(e.Rule + "\x00" + e.About) }

// call is one request.
type call struct {
	url, auth string
	body      []byte
}

func (t *Target) calls(events []Event) ([]call, error) {
	f, ok := formats[t.Format]
	if !ok {
		f = formats[FormatJSON]
	}
	batches := [][]Event{events}
	if f.single {
		batches = make([][]Event, 0, len(events))
		for i := range events {
			batches = append(batches, events[i:i+1])
		}
	}
	out := make([]call, len(batches))
	for i, es := range batches {
		b, err := json.Marshal(f.body(t, es))
		if err != nil {
			return nil, fmt.Errorf("encode events: %w", err)
		}
		out[i] = call{url: t.URL, body: b}
		if f.path != "" && !strings.HasSuffix(t.URL, f.path) {
			out[i].url = strings.TrimSuffix(t.URL, "/") + f.path
		}
		if f.auth != "" && t.Token != "" {
			out[i].auth = f.auth + t.Token
		}
	}
	return out, nil
}

func (c *call) header(h http.Header) {
	h.Set("Content-Type", "application/json")
	if c.auth != "" {
		h.Set("Authorization", c.auth)
	}
}
