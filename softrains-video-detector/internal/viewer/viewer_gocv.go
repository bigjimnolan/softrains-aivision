//go:build !headless

package viewer

import (
	"context"
	"fmt"
	"runtime"
	"time"

	"gocv.io/x/gocv"
)

// Run opens the OpenCV HighGUI window and renders the split-screen detection grid until
// ctx is cancelled, the user presses 'q'/Esc, or the window is closed.
func (v *Viewer) Run(ctx context.Context) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	window := gocv.NewWindow(v.cfg.WindowTitle)
	defer window.Close()
	window.ResizeWindow(v.cfg.Width, v.cfg.Height)

	displayMat := gocv.NewMat()
	defer displayMat.Close()

	waitMs := v.cfg.RefreshMs
	if waitMs < 10 {
		waitMs = 10
	}
	if waitMs > 250 {
		waitMs = 250
	}

	hasShown := false
	for {
		if ctx.Err() != nil {
			return nil
		}

		if v.needsRedraw(time.Now()) || !hasShown {
			composite := v.Compose(time.Now())
			rgbMat, err := gocv.ImageToMatRGB(composite)
			if err != nil {
				return fmt.Errorf("convert composite image to mat: %w", err)
			}
			gocv.CvtColor(rgbMat, &displayMat, gocv.ColorBGRToRGB)
			rgbMat.Close()

			window.IMShow(displayMat)
			hasShown = true
		}

		key := window.WaitKey(waitMs)
		if key == 'q' || key == 'Q' || key == 27 {
			return nil
		}
		if window.GetWindowProperty(gocv.WindowPropertyVisible) < 1 {
			return nil
		}
	}
}
