package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/jvoss/bgpexplorer/internal/auth"
)

// Palette is one set of colors. Pages put them into style sheets, so nothing
// but a plain color gets in.
type Palette struct {
	Primary    string `json:"primary" pattern:"^#[0-9a-fA-F]{6}$" doc:"Buttons, links and selection"`
	Accent     string `json:"accent" pattern:"^#[0-9a-fA-F]{6}$" doc:"VRFs"`
	Background string `json:"background" pattern:"^#[0-9a-fA-F]{6}$" doc:"Behind everything"`
	Surface    string `json:"surface" pattern:"^#[0-9a-fA-F]{6}$" doc:"Tables, panels and the menu"`
	Text       string `json:"text" pattern:"^#[0-9a-fA-F]{6}$"`
	Good       string `json:"good" pattern:"^#[0-9a-fA-F]{6}$" doc:"Up, valid, in use"`
	Warning    string `json:"warning" pattern:"^#[0-9a-fA-F]{6}$" doc:"Changed, worth a look"`
	Critical   string `json:"critical" pattern:"^#[0-9a-fA-F]{6}$" doc:"Down, withdrawn, invalid"`
}

// ThemeColors is a set of colors for light and one for dark.
type ThemeColors struct {
	Light Palette `json:"light"`
	Dark  Palette `json:"dark"`
}

// Theme is how the site looks.
type Theme struct {
	Colors *ThemeColors `json:"colors,omitempty" doc:"Left out for the default colors"`
}

type themeIn struct{ Body Theme }

func (s *Server) registerTheme(api huma.API) {
	const at = "Theme"
	// The sign-in page wears the colors too, so nobody has to sign in for them.
	add(api, public, http.MethodGet, "/theme", "theme", "The colors of the site", at, func(ctx context.Context, _ *empty) (*out[Theme], error) {
		t, err := s.meta.Theme(ctx)
		if err != nil {
			return nil, s.failure(ctx, err)
		}
		var shown Theme
		if t.Colors != nil {
			if err := json.Unmarshal(t.Colors, &shown.Colors); err != nil {
				return nil, s.failure(ctx, err)
			}
		}
		return &out[Theme]{shown}, nil
	})
	add(api, auth.Admin, http.MethodPut, "/theme", "set-theme", "Change the colors of the site, for everyone", at, func(ctx context.Context, in *themeIn) (*out[Theme], error) {
		var colors json.RawMessage
		if in.Body.Colors != nil {
			var err error
			if colors, err = json.Marshal(in.Body.Colors); err != nil {
				return nil, s.failure(ctx, err)
			}
		}
		if err := s.meta.SetTheme(ctx, colors, caller(ctx).Name); err != nil {
			return nil, s.failure(ctx, err)
		}
		s.audit(ctx, "theme.change", "", map[string]any{"colors": in.Body.Colors})
		return &out[Theme]{in.Body}, nil
	})
}
