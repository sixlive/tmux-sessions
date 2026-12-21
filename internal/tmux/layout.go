package tmux

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// LayoutSize returns the window size recorded in a window_layout string.
// tmux before 3.8 prints "csum,WxH,X,Y,..."; 3.8 prints JSON of the form
// {"V":2,"L":{"w":W,"h":H,...}}. Both are accepted.
func LayoutSize(layout string) (w, h int, err error) {
	if strings.HasPrefix(layout, "{") {
		var doc struct {
			L *struct {
				W int `json:"w"`
				H int `json:"h"`
			} `json:"L"`
		}
		if err := json.Unmarshal([]byte(layout), &doc); err != nil {
			return 0, 0, fmt.Errorf("parse layout: %w", err)
		}
		if doc.L == nil || doc.L.W <= 0 || doc.L.H <= 0 {
			return 0, 0, fmt.Errorf("parse layout: no size in %q", layout)
		}
		return doc.L.W, doc.L.H, nil
	}
	parts := strings.SplitN(layout, ",", 3)
	if len(parts) < 3 {
		return 0, 0, fmt.Errorf("parse layout: %q", layout)
	}
	ws, hs, ok := strings.Cut(parts[1], "x")
	if !ok {
		return 0, 0, fmt.Errorf("parse layout: no size in %q", layout)
	}
	if w, err = strconv.Atoi(ws); err != nil || w <= 0 {
		return 0, 0, fmt.Errorf("parse layout: bad width in %q", layout)
	}
	if h, err = strconv.Atoi(hs); err != nil || h <= 0 {
		return 0, 0, fmt.Errorf("parse layout: bad height in %q", layout)
	}
	return w, h, nil
}
