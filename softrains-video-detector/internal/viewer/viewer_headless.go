//go:build headless

package viewer

import (
	"context"
	"fmt"
)

// Run returns an error in headless builds (compiled with `-tags headless` and no OpenCV/CGO dependency).
func (v *Viewer) Run(_ context.Context) error {
	return fmt.Errorf("split-screen viewer is unavailable in headless builds (rebuild without -tags headless)")
}
