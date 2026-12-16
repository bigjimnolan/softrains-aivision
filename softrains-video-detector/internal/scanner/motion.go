package scanner

import "image"

// MotionResult captures the outcome of comparing a previous frame thumbnail against the latest frame thumbnail.
type MotionResult struct {
	Changed        bool    `json:"changed"`
	ChangedPixels  int     `json:"changed_pixels"`
	TotalPixels    int     `json:"total_pixels"`
	ChangedPercent float64 `json:"changed_percent"`
	MeanAbsDiff    float64 `json:"mean_abs_diff"`
}

// BuildGrayscaleThumbnail downsamples img into a w*h 8-bit luma buffer using nearest-neighbor sampling.
func BuildGrayscaleThumbnail(img image.Image, w, h int) []uint8 {
	if img == nil || w <= 0 || h <= 0 {
		return nil
	}
	b := img.Bounds()
	srcW := b.Dx()
	srcH := b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil
	}

	out := make([]uint8, w*h)

	if ycc, ok := img.(*image.YCbCr); ok {
		idx := 0
		for y := 0; y < h; y++ {
			sy := b.Min.Y + (y*srcH)/h
			yOff := (sy - ycc.Rect.Min.Y) * ycc.YStride
			for x := 0; x < w; x++ {
				sx := b.Min.X + (x*srcW)/w
				out[idx] = ycc.Y[yOff+(sx-ycc.Rect.Min.X)]
				idx++
			}
		}
		return out
	}

	if rgba, ok := img.(*image.RGBA); ok {
		idx := 0
		for y := 0; y < h; y++ {
			sy := b.Min.Y + (y*srcH)/h
			row := (sy - rgba.Rect.Min.Y) * rgba.Stride
			for x := 0; x < w; x++ {
				sx := b.Min.X + (x*srcW)/w
				off := row + (sx-rgba.Rect.Min.X)*4
				r := uint32(rgba.Pix[off])
				g := uint32(rgba.Pix[off+1])
				bl := uint32(rgba.Pix[off+2])
				out[idx] = uint8((299*r + 587*g + 114*bl) / 1000)
				idx++
			}
		}
		return out
	}

	idx := 0
	for y := 0; y < h; y++ {
		sy := b.Min.Y + (y*srcH)/h
		for x := 0; x < w; x++ {
			sx := b.Min.X + (x*srcW)/w
			r, g, bl, _ := img.At(sx, sy).RGBA()
			out[idx] = uint8((299*(r>>8) + 587*(g>>8) + 114*(bl>>8)) / 1000)
			idx++
		}
	}
	return out
}

// CompareThumbnails performs quick-and-dirty motion detection by counting grayscale pixels
// whose absolute difference meets or exceeds pixelDiffThreshold.
func CompareThumbnails(prev, curr []uint8, pixelDiffThreshold int, changedPercentThreshold float64) MotionResult {
	if len(prev) == 0 || len(curr) == 0 || len(prev) != len(curr) {
		return MotionResult{Changed: true}
	}

	total := len(curr)
	changed := 0
	var diffSum int64

	for i := 0; i < total; i++ {
		d := int(curr[i]) - int(prev[i])
		if d < 0 {
			d = -d
		}
		diffSum += int64(d)
		if d >= pixelDiffThreshold {
			changed++
		}
	}

	pct := (float64(changed) * 100.0) / float64(total)
	mean := float64(diffSum) / float64(total)

	return MotionResult{
		Changed:        pct >= changedPercentThreshold,
		ChangedPixels:  changed,
		TotalPixels:    total,
		ChangedPercent: pct,
		MeanAbsDiff:    mean,
	}
}
