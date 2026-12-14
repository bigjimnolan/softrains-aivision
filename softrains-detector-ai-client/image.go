package aiclient

import "image"

// ResizeNearestRGBA scales src into a dstW x dstH RGBA image using nearest-neighbor sampling
// (matching golang.org/x/image/draw.NearestNeighbor with zero external dependencies).
func ResizeNearestRGBA(src image.Image, dstW, dstH int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	sb := src.Bounds()
	srcW := sb.Dx()
	srcH := sb.Dy()
	if srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 {
		return dst
	}

	// Fast path for *image.RGBA sources.
	if srcRGBA, ok := src.(*image.RGBA); ok {
		for y := 0; y < dstH; y++ {
			sy := sb.Min.Y + (y*srcH)/dstH
			srcRow := (sy - srcRGBA.Rect.Min.Y) * srcRGBA.Stride
			dstRow := y * dst.Stride
			for x := 0; x < dstW; x++ {
				sx := sb.Min.X + (x*srcW)/dstW
				si := srcRow + (sx-srcRGBA.Rect.Min.X)*4
				di := dstRow + x*4
				dst.Pix[di] = srcRGBA.Pix[si]
				dst.Pix[di+1] = srcRGBA.Pix[si+1]
				dst.Pix[di+2] = srcRGBA.Pix[si+2]
				dst.Pix[di+3] = srcRGBA.Pix[si+3]
			}
		}
		return dst
	}

	for y := 0; y < dstH; y++ {
		sy := sb.Min.Y + (y*srcH)/dstH
		dstRow := y * dst.Stride
		for x := 0; x < dstW; x++ {
			sx := sb.Min.X + (x*srcW)/dstW
			r, g, b, a := src.At(sx, sy).RGBA()
			di := dstRow + x*4
			dst.Pix[di] = byte(r >> 8)
			dst.Pix[di+1] = byte(g >> 8)
			dst.Pix[di+2] = byte(b >> 8)
			dst.Pix[di+3] = byte(a >> 8)
		}
	}
	return dst
}

// ImageToRGB24 converts an image.Image into packed 24-bit RGB bytes (width * height * 3).
func ImageToRGB24(img image.Image) []byte {
	bounds := img.Bounds()
	w := bounds.Dx()
	h := bounds.Dy()
	rgb := make([]byte, w*h*3)

	if rgba, ok := img.(*image.RGBA); ok {
		idx := 0
		for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
			row := (y - rgba.Rect.Min.Y) * rgba.Stride
			for x := bounds.Min.X; x < bounds.Max.X; x++ {
				off := row + (x-rgba.Rect.Min.X)*4
				rgb[idx] = rgba.Pix[off]
				rgb[idx+1] = rgba.Pix[off+1]
				rgb[idx+2] = rgba.Pix[off+2]
				idx += 3
			}
		}
		return rgb
	}

	idx := 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			rgb[idx] = byte(r >> 8)
			rgb[idx+1] = byte(g >> 8)
			rgb[idx+2] = byte(b >> 8)
			idx += 3
		}
	}
	return rgb
}

// BuildDetection converts a normalized detection into pixel coordinates and applies FilterCriteria.
// Any zero-valued Max*Ratio or MinBox* threshold is treated as disabled so callers can opt into only the filters they need.
func BuildDetection(raw RawDetection, frameW, frameH int, criteria FilterCriteria) (Detection, bool) {
	if raw.Confidence < criteria.ConfidenceThreshold {
		return Detection{}, false
	}

	x := int(raw.X * float32(frameW))
	y := int(raw.Y * float32(frameH))
	w := int(raw.Width * float32(frameW))
	h := int(raw.Height * float32(frameH))

	if criteria.MinBoxWidth > 0 && w < criteria.MinBoxWidth {
		return Detection{}, false
	}
	if criteria.MinBoxHeight > 0 && h < criteria.MinBoxHeight {
		return Detection{}, false
	}

	boxArea := w * h
	if criteria.MinBoxArea > 0 && boxArea < criteria.MinBoxArea {
		return Detection{}, false
	}

	frameArea := frameW * frameH
	if criteria.MaxAreaRatio > 0 && float32(boxArea) > criteria.MaxAreaRatio*float32(frameArea) {
		return Detection{}, false
	}
	if criteria.MaxWidthRatio > 0 && float32(w) > criteria.MaxWidthRatio*float32(frameW) {
		return Detection{}, false
	}
	if criteria.MaxHeightRatio > 0 && float32(h) > criteria.MaxHeightRatio*float32(frameH) {
		return Detection{}, false
	}

	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	if x+w > frameW {
		w = frameW - x
	}
	if y+h > frameH {
		h = frameH - y
	}
	if w <= 0 || h <= 0 {
		return Detection{}, false
	}

	det := Detection{
		ClassID:     raw.ClassID,
		BoundingBox: image.Rect(x, y, x+w, y+h),
		Confidence:  raw.Confidence,
		Center: image.Point{
			X: x + w/2,
			Y: y + h/2,
		},
	}
	if raw.Pose != nil && len(*raw.Pose) > 0 {
		det.Pose = make(Pose, len(*raw.Pose))
		for k, v := range *raw.Pose {
			det.Pose[k] = v
		}
	}
	return det, true
}

// FilterDetections converts and filters a slice of raw detections into pixel-space Detections.
func FilterDetections(raw []RawDetection, frameW, frameH int, criteria FilterCriteria) []Detection {
	if len(raw) == 0 {
		return nil
	}
	out := make([]Detection, 0, len(raw))
	for _, r := range raw {
		if det, ok := BuildDetection(r, frameW, frameH, criteria); ok {
			out = append(out, det)
		}
	}
	return out
}
