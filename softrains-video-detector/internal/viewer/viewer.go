package viewer

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"strings"
	"sync"
	"time"

	aiclient "softrains-detector-ai-client"
	"softrains-video-detector/internal/config"
	"softrains-video-detector/internal/discovery"
)

var (
	gridDividerColor  = color.RGBA{R: 40, G: 40, B: 40, A: 255}
	labelWaitingColor = color.RGBA{R: 180, G: 180, B: 180, A: 255}
	labelOnlineColor  = color.RGBA{R: 120, G: 210, B: 120, A: 255}
	labelOfflineColor = color.RGBA{R: 255, G: 85, B: 85, A: 255}
)

type viewerTile struct {
	img       *image.RGBA
	updatedAt time.Time
}

type cameraStatus struct {
	online     bool
	hasError   bool
	frameCount uint64
	lastSeen   time.Time
}

// Viewer renders a split-screen grid showing live scanned camera frames and pinning
// annotated detections per camera for a configurable hold duration (default 60 minutes).
type Viewer struct {
	cfg config.ViewerConfig

	mu        sync.Mutex
	cameras   []discovery.Camera
	camByIP   map[string]discovery.Camera
	cols      int
	rows      int
	tileW     int
	tileH     int
	tiles     map[string]viewerTile // pinned detection tiles (held for EffectiveDetectionHold)
	liveTiles map[string]viewerTile // continuously updated live camera frames
	statuses  map[string]cameraStatus
	dirty     bool
}

// ComputeGrid chooses a compact split-screen grid (cols x rows) for n cameras.
func ComputeGrid(n int) (cols, rows int) {
	if n <= 1 {
		return 1, 1
	}
	if n == 2 {
		return 2, 1
	}
	cols = int(math.Ceil(math.Sqrt(float64(n))))
	rows = (n + cols - 1) / cols
	return cols, rows
}

// New constructs a split-screen detection viewer for the given camera list.
func New(cfg config.ViewerConfig, cameras []discovery.Camera) *Viewer {
	if cfg.WindowTitle == "" {
		cfg.WindowTitle = config.DefaultViewerTitle
	}
	if cfg.Width <= 0 {
		cfg.Width = config.DefaultViewerWidth
	}
	if cfg.Height <= 0 {
		cfg.Height = config.DefaultViewerHeight
	}
	if cfg.RefreshMs <= 0 {
		cfg.RefreshMs = config.DefaultViewerRefreshMs
	}

	cols, rows := ComputeGrid(len(cameras))
	tileW := maxInt(1, cfg.Width/cols)
	tileH := maxInt(1, cfg.Height/rows)

	camCopy := make([]discovery.Camera, len(cameras))
	copy(camCopy, cameras)
	camByIP := make(map[string]discovery.Camera, len(cameras))
	for _, c := range camCopy {
		camByIP[c.IP] = c
	}

	return &Viewer{
		cfg:       cfg,
		cameras:   camCopy,
		camByIP:   camByIP,
		cols:      cols,
		rows:      rows,
		tileW:     tileW,
		tileH:     tileH,
		tiles:     make(map[string]viewerTile, len(cameras)),
		liveTiles: make(map[string]viewerTile, len(cameras)),
		statuses:  make(map[string]cameraStatus, len(cameras)),
		dirty:     true,
	}
}

// GridDimensions returns the computed (cols, rows, tileWidth, tileHeight) layout.
func (v *Viewer) GridDimensions() (cols, rows, tileW, tileH int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.cols, v.rows, v.tileW, v.tileH
}

// UpdateCameras dynamically reconciles the camera panes when periodic rediscovery adds, removes,
// or updates cameras (including migrating pinned detections when a camera's DHCP IP changes with the same MAC).
func (v *Viewer) UpdateCameras(cameras []discovery.Camera) {
	v.mu.Lock()
	defer v.mu.Unlock()

	oldMACToIP := make(map[string]string, len(v.cameras))
	for _, c := range v.cameras {
		if c.MAC != "" {
			oldMACToIP[strings.ToLower(c.MAC)] = c.IP
		}
	}

	newCols, newRows := ComputeGrid(len(cameras))
	newTileW := maxInt(1, v.cfg.Width/newCols)
	newTileH := maxInt(1, v.cfg.Height/newRows)
	resizedGrid := newTileW != v.tileW || newTileH != v.tileH

	newCams := make([]discovery.Camera, len(cameras))
	copy(newCams, cameras)
	newByIP := make(map[string]discovery.Camera, len(cameras))
	newTiles := make(map[string]viewerTile, len(cameras))
	newLive := make(map[string]viewerTile, len(cameras))
	newStatuses := make(map[string]cameraStatus, len(cameras))

	for _, c := range newCams {
		newByIP[c.IP] = c
		sourceIP := c.IP
		if _, ok := v.camByIP[sourceIP]; !ok && c.MAC != "" {
			if prevIP, found := oldMACToIP[strings.ToLower(c.MAC)]; found {
				sourceIP = prevIP
			}
		}

		if det, ok := v.tiles[sourceIP]; ok && det.img != nil {
			if resizedGrid {
				det.img, _ = fitImageToTileArea(det.img, newTileW, newTileH)
			}
			newTiles[c.IP] = det
		}
		if live, ok := v.liveTiles[sourceIP]; ok && live.img != nil {
			if resizedGrid {
				live.img, _ = fitImageToTileArea(live.img, newTileW, newTileH)
			}
			newLive[c.IP] = live
		}
		if st, ok := v.statuses[sourceIP]; ok {
			newStatuses[c.IP] = st
		}
	}

	v.cameras = newCams
	v.camByIP = newByIP
	v.cols = newCols
	v.rows = newRows
	v.tileW = newTileW
	v.tileH = newTileH
	v.tiles = newTiles
	v.liveTiles = newLive
	v.statuses = newStatuses
	v.dirty = true
}

// UpdateDetection stores a pre-rendered detection image for camIP, fitted to its pane using area averaging.
// The detection stays pinned for cfg.EffectiveDetectionHold().
func (v *Viewer) UpdateDetection(camIP string, annotated image.Image, at time.Time) {
	if annotated == nil {
		return
	}
	v.mu.Lock()
	tileW, tileH := v.tileW, v.tileH
	v.mu.Unlock()

	fitted, _ := fitImageToTileArea(annotated, tileW, tileH)

	v.mu.Lock()
	v.tiles[camIP] = viewerTile{
		img:       fitted,
		updatedAt: at,
	}
	delete(v.liveTiles, camIP)
	v.dirty = true
	v.mu.Unlock()
}

// UpdateDetectionFrame downscales the raw camera image to the pane with area-averaging (INTER_AREA equivalent)
// and then draws bounding boxes, pose keypoints, and labels directly at native 1:1 tile pixel resolution.
// The detection stays pinned for cfg.EffectiveDetectionHold().
func (v *Viewer) UpdateDetectionFrame(camIP string, rawImg image.Image, dets []aiclient.Detection, header string, at time.Time) {
	if rawImg == nil {
		return
	}
	v.mu.Lock()
	tileW, tileH := v.tileW, v.tileH
	v.mu.Unlock()

	fitted, dstRect := fitImageToTileArea(rawImg, tileW, tileH)
	scaledDets := scaleDetectionsToRect(dets, rawImg.Bounds(), dstRect)
	rendered := RenderDetectionOverlay(fitted, scaledDets, header)

	v.mu.Lock()
	v.tiles[camIP] = viewerTile{
		img:       rendered,
		updatedAt: at,
	}
	delete(v.liveTiles, camIP)
	v.dirty = true
	v.mu.Unlock()
}

// UpdateLiveFrame updates the live preview tile for camIP when no detection is currently pinned
// (or after the previous detection's hold timer has expired).
func (v *Viewer) UpdateLiveFrame(camIP string, rawImg image.Image, frameNum uint64, at time.Time) {
	if rawImg == nil {
		return
	}

	hold := v.cfg.EffectiveDetectionHold()
	v.mu.Lock()
	if det, ok := v.tiles[camIP]; ok && det.img != nil {
		if hold <= 0 || at.Sub(det.updatedAt) <= hold {
			v.mu.Unlock()
			return
		}
		delete(v.tiles, camIP)
	}
	tileW, tileH := v.tileW, v.tileH
	cam := v.camByIP[camIP]
	v.mu.Unlock()

	fitted, _ := fitImageToTileArea(rawImg, tileW, tileH)
	labelScale := 1
	if tileW >= 900 {
		labelScale = 2
	}
	if cam.IP == "" {
		cam.IP = camIP
	}
	liveLabel := formatLiveTileLabel(cam, frameNum, at)
	drawTileLabelTopLeft(fitted, fitted.Bounds(), liveLabel, labelOnlineColor, labelScale)

	v.mu.Lock()
	if det, ok := v.tiles[camIP]; ok && det.img != nil && (hold <= 0 || at.Sub(det.updatedAt) <= hold) {
		v.mu.Unlock()
		return
	}
	v.liveTiles[camIP] = viewerTile{
		img:       fitted,
		updatedAt: at,
	}
	v.dirty = true
	v.mu.Unlock()
}

// UpdateCameraStatus records live reporting health for a camera so blank (and active) tiles
// clearly show which cameras are reporting frames vs offline.
func (v *Viewer) UpdateCameraStatus(camIP string, frameNum uint64, errMsg string, at time.Time) {
	v.mu.Lock()
	st := v.statuses[camIP]
	if errMsg != "" {
		st.hasError = true
	} else {
		st.online = true
		st.hasError = false
		st.frameCount = frameNum
		st.lastSeen = at
	}
	v.statuses[camIP] = st
	v.dirty = true
	v.mu.Unlock()
}

// ClearCamera resets a camera's pane back to blank.
func (v *Viewer) ClearCamera(camIP string) {
	v.mu.Lock()
	_, hasDet := v.tiles[camIP]
	_, hasLive := v.liveTiles[camIP]
	if hasDet || hasLive {
		delete(v.tiles, camIP)
		delete(v.liveTiles, camIP)
		v.dirty = true
	}
	v.mu.Unlock()
}

// Compose builds the full split-screen canvas.
// For each camera:
//  1. If a detection is within the configured hold window (default 60m), show the pinned detection tile.
//  2. Otherwise, if a live scanned frame is available, show the continuously updated live tile.
//  3. Otherwise, leave the pane blank black with a top-left camera/status label.
func (v *Viewer) Compose(now time.Time) *image.RGBA {
	canvas := image.NewRGBA(image.Rect(0, 0, v.cfg.Width, v.cfg.Height))
	for i := 3; i < len(canvas.Pix); i += 4 {
		canvas.Pix[i] = 255
	}

	hold := v.cfg.EffectiveDetectionHold()

	v.mu.Lock()
	labelScale := 1
	if v.tileW >= 900 {
		labelScale = 2
	}
	cols, rows, tileW, tileH := v.cols, v.rows, v.tileW, v.tileH

	for idx, cam := range v.cameras {
		col := idx % cols
		row := idx / cols
		dstRect := image.Rect(
			col*tileW,
			row*tileH,
			(col+1)*tileW,
			(row+1)*tileH,
		)

		st := v.statuses[cam.IP]
		tile, ok := v.tiles[cam.IP]
		if ok && tile.img != nil {
			if hold > 0 && now.Sub(tile.updatedAt) > hold {
				delete(v.tiles, cam.IP)
				ok = false
			}
		}

		if ok && tile.img != nil {
			draw.Draw(canvas, dstRect, tile.img, image.Point{}, draw.Src)
			if st.hasError {
				drawTileBadgeTopRight(canvas, dstRect, "OFFLINE", labelOfflineColor, labelScale)
			}
			continue
		}

		if live, hasLive := v.liveTiles[cam.IP]; hasLive && live.img != nil {
			draw.Draw(canvas, dstRect, live.img, image.Point{}, draw.Src)
			if st.hasError {
				drawTileBadgeTopRight(canvas, dstRect, "OFFLINE", labelOfflineColor, labelScale)
			}
			continue
		}

		label, labelColor := formatBlankTileLabel(cam, st)
		drawTileLabelTopLeft(canvas, dstRect, label, labelColor, labelScale)
	}
	v.dirty = false
	v.mu.Unlock()

	drawGridDividers(canvas, cols, rows, tileW, tileH, gridDividerColor)
	return canvas
}

func (v *Viewer) needsRedraw(now time.Time) bool {
	hold := v.cfg.EffectiveDetectionHold()
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.dirty {
		return true
	}
	if hold > 0 {
		for _, tile := range v.tiles {
			if now.Sub(tile.updatedAt) > hold {
				return true
			}
		}
	}
	return false
}

func formatCameraDisplayName(cam discovery.Camera) string {
	if cam.Name != "" {
		return fmt.Sprintf("%s (%s)", cam.IP, cam.Name)
	}
	if cam.Model != "" {
		return fmt.Sprintf("%s (%s)", cam.IP, cam.Model)
	}
	return cam.IP
}

func formatLiveTileLabel(cam discovery.Camera, frameNum uint64, at time.Time) string {
	return fmt.Sprintf("%s | LIVE | F:%d | %s", formatCameraDisplayName(cam), frameNum, at.Format("15:04:05"))
}

func formatBlankTileLabel(cam discovery.Camera, st cameraStatus) (string, color.RGBA) {
	name := formatCameraDisplayName(cam)
	switch {
	case st.hasError:
		return fmt.Sprintf("%s | OFFLINE", name), labelOfflineColor
	case st.online:
		return fmt.Sprintf("%s | ONLINE | F:%d | %s", name, st.frameCount, st.lastSeen.Format("15:04:05")), labelOnlineColor
	default:
		return fmt.Sprintf("%s | WAITING", name), labelWaitingColor
	}
}

func drawTileLabelTopLeft(canvas *image.RGBA, tileRect image.Rectangle, text string, fg color.RGBA, scale int) {
	sub, ok := canvas.SubImage(tileRect).(*image.RGBA)
	if !ok {
		return
	}
	pad := 3 * scale
	margin := 6 * scale
	tw, th := measureText(text, scale)
	x := tileRect.Min.X + margin
	y := tileRect.Min.Y + margin
	bgRect := image.Rect(x, y, x+tw+pad*2, y+th+pad*2).Intersect(tileRect)
	fillRectAlpha(sub, bgRect, overlayTextBg)
	drawText(sub, x+pad, y+pad, text, fg, scale)
}

func drawTileBadgeTopRight(canvas *image.RGBA, tileRect image.Rectangle, text string, fg color.RGBA, scale int) {
	sub, ok := canvas.SubImage(tileRect).(*image.RGBA)
	if !ok {
		return
	}
	pad := 3 * scale
	margin := 6 * scale
	tw, th := measureText(text, scale)
	boxW := tw + pad*2
	x := tileRect.Max.X - margin - boxW
	if x < tileRect.Min.X+margin {
		x = tileRect.Min.X + margin
	}
	y := tileRect.Min.Y + margin
	bgRect := image.Rect(x, y, x+boxW, y+th+pad*2).Intersect(tileRect)
	fillRectAlpha(sub, bgRect, overlayTextBg)
	drawText(sub, x+pad, y+pad, text, fg, scale)
}

func scaleDetectionsToRect(dets []aiclient.Detection, srcBounds, dstRect image.Rectangle) []aiclient.Detection {
	srcW := srcBounds.Dx()
	srcH := srcBounds.Dy()
	dstW := dstRect.Dx()
	dstH := dstRect.Dy()
	if len(dets) == 0 || srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 {
		return nil
	}

	scaleX := float64(dstW) / float64(srcW)
	scaleY := float64(dstH) / float64(srcH)

	out := make([]aiclient.Detection, len(dets))
	for i, d := range dets {
		minX := dstRect.Min.X + int(math.Round(float64(d.BoundingBox.Min.X-srcBounds.Min.X)*scaleX))
		minY := dstRect.Min.Y + int(math.Round(float64(d.BoundingBox.Min.Y-srcBounds.Min.Y)*scaleY))
		maxX := dstRect.Min.X + int(math.Round(float64(d.BoundingBox.Max.X-srcBounds.Min.X)*scaleX))
		maxY := dstRect.Min.Y + int(math.Round(float64(d.BoundingBox.Max.Y-srcBounds.Min.Y)*scaleY))
		if maxX <= minX {
			maxX = minX + 1
		}
		if maxY <= minY {
			maxY = minY + 1
		}
		out[i] = aiclient.Detection{
			ClassID:     d.ClassID,
			BoundingBox: image.Rect(minX, minY, maxX, maxY),
			Confidence:  d.Confidence,
			Center:      image.Pt((minX+maxX)/2, (minY+maxY)/2),
			Pose:        d.Pose,
		}
	}
	return out
}

// fitImageToTileArea scales src into a tileW x tileH RGBA image preserving aspect ratio (letterboxed on black).
// Downscaling uses exact sub-pixel area averaging (equivalent to OpenCV INTER_AREA) to avoid nearest-neighbor aliasing;
// upscaling uses bilinear interpolation.
func fitImageToTileArea(src image.Image, tileW, tileH int) (*image.RGBA, image.Rectangle) {
	tile := image.NewRGBA(image.Rect(0, 0, tileW, tileH))
	for i := 3; i < len(tile.Pix); i += 4 {
		tile.Pix[i] = 255
	}

	sb := src.Bounds()
	srcW := sb.Dx()
	srcH := sb.Dy()
	if srcW <= 0 || srcH <= 0 || tileW <= 0 || tileH <= 0 {
		return tile, image.Rectangle{}
	}

	scaleX := float64(tileW) / float64(srcW)
	scaleY := float64(tileH) / float64(srcH)
	scale := scaleX
	if scaleY < scale {
		scale = scaleY
	}
	dstW := maxInt(1, int(math.Round(float64(srcW)*scale)))
	dstH := maxInt(1, int(math.Round(float64(srcH)*scale)))
	if dstW > tileW {
		dstW = tileW
	}
	if dstH > tileH {
		dstH = tileH
	}
	offX := (tileW - dstW) / 2
	offY := (tileH - dstH) / 2
	dstRect := image.Rect(offX, offY, offX+dstW, offY+dstH)

	srcRGBA, ok := src.(*image.RGBA)
	if !ok {
		srcRGBA = image.NewRGBA(image.Rect(0, 0, srcW, srcH))
		draw.Draw(srcRGBA, srcRGBA.Bounds(), src, sb.Min, draw.Src)
	}
	sMinX := srcRGBA.Rect.Min.X
	sMinY := srcRGBA.Rect.Min.Y

	if dstW < srcW || dstH < srcH {
		scaleDownAreaRGBA(srcRGBA, sMinX, sMinY, srcW, srcH, tile, offX, offY, dstW, dstH)
	} else {
		scaleUpBilinearRGBA(srcRGBA, sMinX, sMinY, srcW, srcH, tile, offX, offY, dstW, dstH)
	}
	return tile, dstRect
}

func scaleDownAreaRGBA(src *image.RGBA, sMinX, sMinY, srcW, srcH int, dst *image.RGBA, offX, offY, dstW, dstH int) {
	ratioX := float64(srcW) / float64(dstW)
	ratioY := float64(srcH) / float64(dstH)

	type span struct {
		start  int
		end    int
		wStart float64
		wEnd   float64
	}
	xSpans := make([]span, dstW)
	for dx := 0; dx < dstW; dx++ {
		fx0 := float64(dx) * ratioX
		fx1 := float64(dx+1) * ratioX
		if fx1 > float64(srcW) {
			fx1 = float64(srcW)
		}
		ix0 := int(math.Floor(fx0))
		ix1 := int(math.Ceil(fx1))
		if ix1 > srcW {
			ix1 = srcW
		}
		if ix1 <= ix0 {
			ix1 = ix0 + 1
		}
		wStart := math.Min(float64(ix0+1), fx1) - fx0
		wEnd := fx1 - math.Max(float64(ix1-1), fx0)
		xSpans[dx] = span{start: ix0, end: ix1, wStart: wStart, wEnd: wEnd}
	}

	invArea := 1.0 / (ratioX * ratioY)

	for dy := 0; dy < dstH; dy++ {
		fy0 := float64(dy) * ratioY
		fy1 := float64(dy+1) * ratioY
		if fy1 > float64(srcH) {
			fy1 = float64(srcH)
		}
		iy0 := int(math.Floor(fy0))
		iy1 := int(math.Ceil(fy1))
		if iy1 > srcH {
			iy1 = srcH
		}
		if iy1 <= iy0 {
			iy1 = iy0 + 1
		}

		dstRow := (offY + dy) * dst.Stride
		for dx := 0; dx < dstW; dx++ {
			xs := xSpans[dx]
			var rSum, gSum, bSum float64

			for sy := iy0; sy < iy1; sy++ {
				wy := 1.0
				if sy == iy0 {
					wy = math.Min(float64(sy+1), fy1) - fy0
				} else if sy == iy1-1 {
					wy = fy1 - float64(sy)
				}
				srcRow := sy*src.Stride + (sMinY-src.Rect.Min.Y)*src.Stride

				var rowR, rowG, rowB float64
				if xs.end-xs.start == 1 {
					off := srcRow + (xs.start+(sMinX-src.Rect.Min.X))*4
					w := xs.wStart
					rowR = float64(src.Pix[off]) * w
					rowG = float64(src.Pix[off+1]) * w
					rowB = float64(src.Pix[off+2]) * w
				} else {
					off0 := srcRow + (xs.start+(sMinX-src.Rect.Min.X))*4
					rowR = float64(src.Pix[off0]) * xs.wStart
					rowG = float64(src.Pix[off0+1]) * xs.wStart
					rowB = float64(src.Pix[off0+2]) * xs.wStart

					var intR, intG, intB uint32
					for sx := xs.start + 1; sx < xs.end-1; sx++ {
						off := srcRow + (sx+(sMinX-src.Rect.Min.X))*4
						intR += uint32(src.Pix[off])
						intG += uint32(src.Pix[off+1])
						intB += uint32(src.Pix[off+2])
					}
					rowR += float64(intR)
					rowG += float64(intG)
					rowB += float64(intB)

					offLast := srcRow + (xs.end-1+(sMinX-src.Rect.Min.X))*4
					rowR += float64(src.Pix[offLast]) * xs.wEnd
					rowG += float64(src.Pix[offLast+1]) * xs.wEnd
					rowB += float64(src.Pix[offLast+2]) * xs.wEnd
				}

				rSum += rowR * wy
				gSum += rowG * wy
				bSum += rowB * wy
			}

			di := dstRow + (offX+dx)*4
			dst.Pix[di] = clampByte(rSum * invArea)
			dst.Pix[di+1] = clampByte(gSum * invArea)
			dst.Pix[di+2] = clampByte(bSum * invArea)
			dst.Pix[di+3] = 255
		}
	}
}

func scaleUpBilinearRGBA(src *image.RGBA, sMinX, sMinY, srcW, srcH int, dst *image.RGBA, offX, offY, dstW, dstH int) {
	for dy := 0; dy < dstH; dy++ {
		fy := (float64(dy)+0.5)*float64(srcH)/float64(dstH) - 0.5
		if fy < 0 {
			fy = 0
		}
		y0 := int(math.Floor(fy))
		y1 := minInt(y0+1, srcH-1)
		wy := fy - float64(y0)
		wy0 := 1.0 - wy

		row0 := (y0 + (sMinY - src.Rect.Min.Y)) * src.Stride
		row1 := (y1 + (sMinY - src.Rect.Min.Y)) * src.Stride
		dstRow := (offY + dy) * dst.Stride

		for dx := 0; dx < dstW; dx++ {
			fx := (float64(dx)+0.5)*float64(srcW)/float64(dstW) - 0.5
			if fx < 0 {
				fx = 0
			}
			x0 := int(math.Floor(fx))
			x1 := minInt(x0+1, srcW-1)
			wx := fx - float64(x0)
			wx0 := 1.0 - wx

			c00 := row0 + (x0+(sMinX-src.Rect.Min.X))*4
			c10 := row0 + (x1+(sMinX-src.Rect.Min.X))*4
			c01 := row1 + (x0+(sMinX-src.Rect.Min.X))*4
			c11 := row1 + (x1+(sMinX-src.Rect.Min.X))*4

			w00 := wx0 * wy0
			w10 := wx * wy0
			w01 := wx0 * wy
			w11 := wx * wy

			di := dstRow + (offX+dx)*4
			dst.Pix[di] = clampByte(float64(src.Pix[c00])*w00 + float64(src.Pix[c10])*w10 + float64(src.Pix[c01])*w01 + float64(src.Pix[c11])*w11)
			dst.Pix[di+1] = clampByte(float64(src.Pix[c00+1])*w00 + float64(src.Pix[c10+1])*w10 + float64(src.Pix[c01+1])*w01 + float64(src.Pix[c11+1])*w11)
			dst.Pix[di+2] = clampByte(float64(src.Pix[c00+2])*w00 + float64(src.Pix[c10+2])*w10 + float64(src.Pix[c01+2])*w01 + float64(src.Pix[c11+2])*w11)
			dst.Pix[di+3] = 255
		}
	}
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

func drawGridDividers(canvas *image.RGBA, cols, rows, tileW, tileH int, c color.RGBA) {
	b := canvas.Bounds()
	for col := 1; col < cols; col++ {
		x := col * tileW
		if x >= b.Min.X && x < b.Max.X {
			for y := b.Min.Y; y < b.Max.Y; y++ {
				canvas.SetRGBA(x, y, c)
			}
		}
	}
	for row := 1; row < rows; row++ {
		y := row * tileH
		if y >= b.Min.Y && y < b.Max.Y {
			for x := b.Min.X; x < b.Max.X; x++ {
				canvas.SetRGBA(x, y, c)
			}
		}
	}
}
