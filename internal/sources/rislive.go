package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// PublicUpdate is a change that a vantage point outside saw.
type PublicUpdate struct {
	Time      time.Time    `ch:"ts" json:"time"`
	Prefix    netip.Prefix `ch:"-" json:"prefix"`
	Withdrawn bool         `ch:"-" json:"withdrawn"`
	Collector string       `ch:"collector" json:"collector"`
	Peer      string       `ch:"peer" json:"peer"`
	PeerAS    uint32       `ch:"peer_as" json:"peer_as"`
	Path      []uint32     `ch:"path" json:"path"`
}

// Feed is a source that tells about changes as they happen.
type Feed interface {
	Source
	// Follow reports changes until the context ends or the connection fails. It
	// may report others too, which came in the same message.
	Follow(ctx context.Context, what Followed, tell func(PublicUpdate)) error
}

// RISLive streams what the RIPE NCC's collectors hear, seconds after the fact.
type RISLive struct{ URL string }

// Info describes the source.
func (*RISLive) Info() SourceInfo {
	return SourceInfo{"ris-live", "RIS Live", "A live stream of public route changes, for monitors of your public prefixes", "ris-live.ripe.net"}
}

type risMessage struct {
	Type string `json:"type"`
	Data struct {
		Message       string            `json:"message"` // Of an error.
		Timestamp     float64           `json:"timestamp"`
		Peer          string            `json:"peer"`
		PeerASN       json.Number       `json:"peer_asn"`
		Host          string            `json:"host"`
		Path          []json.RawMessage `json:"path"`
		Announcements []struct {
			Prefixes []netip.Prefix `json:"prefixes"`
		} `json:"announcements"`
		Withdrawals []netip.Prefix `json:"withdrawals"`
	} `json:"data"`
}

const (
	maxMessage = 4 << 20
	pingEvery  = 30 * time.Second
)

// Follow subscribes to the prefixes and networks.
func (r *RISLive) Follow(ctx context.Context, what Followed, tell func(PublicUpdate)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	dctx, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	c, _, err := websocket.Dial(dctx, r.URL, &websocket.DialOptions{HTTPHeader: http.Header{"User-Agent": {"looking-glass"}}}) //nolint:bodyclose // the library closes it
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = c.CloseNow() }()
	c.SetReadLimit(maxMessage)
	var asks []map[string]any
	for _, p := range what.Prefixes {
		asks = append(asks, map[string]any{"type": "UPDATE", "prefix": p.String(), "moreSpecific": true, "lessSpecific": false})
	}
	for _, n := range what.Networks {
		asks = append(asks, map[string]any{"type": "UPDATE", "path": strconv.FormatUint(uint64(n), 10) + "$"})
	}
	for _, a := range asks {
		if err := wsjson.Write(ctx, c, map[string]any{"type": "ris_subscribe", "data": a}); err != nil {
			return fmt.Errorf("subscribe: %w", err)
		}
	}
	// A connection that died without a word shows in a ping without an answer.
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(pingEvery):
			}
			pctx, done := context.WithTimeout(ctx, pingEvery)
			err := c.Ping(pctx)
			done()
			if err != nil {
				return
			}
		}
	}()
	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}
		var m risMessage
		if json.Unmarshal(b, &m) != nil {
			continue // One strange message is no reason to miss the others.
		}
		switch m.Type {
		case "ris_error":
			return errors.New("refused: " + m.Data.Message)
		case "ris_message":
			m.report(tell)
		}
	}
}

func (m *risMessage) report(tell func(PublicUpdate)) {
	d := &m.Data
	asn, _ := d.PeerASN.Int64()
	u := PublicUpdate{Time: time.UnixMilli(int64(d.Timestamp * 1000)).UTC(), Collector: d.Host, Peer: d.Peer, PeerAS: uint32(asn)} //nolint:gosec // an AS number
	for _, w := range d.Withdrawals {
		u.Prefix, u.Withdrawn = w, true
		tell(u)
	}
	u.Withdrawn = false
	for _, hop := range d.Path {
		var n uint32
		if json.Unmarshal(hop, &n) == nil { // Anything else is a set, which names no single AS.
			u.Path = append(u.Path, n)
		}
	}
	for _, a := range d.Announcements {
		for _, p := range a.Prefixes {
			u.Prefix = p
			tell(u)
		}
	}
}
