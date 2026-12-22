package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const (
	ganttCanvasID = "wl_gantt_canvas"
	ganttLabelW   = float32(104)
	ganttDateH    = float32(44)
	ganttMetricH  = float32(34)
	ganttBodyPadY = float32(12)
	ganttLaneH    = float32(50)
	ganttBarH     = float32(36)
)

type ganttBar struct {
	Task     godeplugin.ScheduleTask
	StartCol int
	EndCol   int
	Lane     int
}

func ganttDayWidth(w *workload) float32 {
	if w == nil || len(w.Days) <= 1 {
		return 1280
	}
	if len(w.Days) <= 5 {
		return 260
	}
	return 168
}

func ganttMinZoom(w *workload) float32 {
	if w != nil && len(w.Days) > 7 {
		// Keep month columns readable and horizontally pannable instead of shrinking to tiny text.
		return 0.9
	}
	return 0.6
}

func layoutGanttBars(w *workload) ([]ganttBar, int) {
	if w == nil || len(w.Days) == 0 || len(w.Tasks) == 0 {
		return nil, 0
	}
	bars := make([]ganttBar, 0, len(w.Tasks))
	seen := make(map[string]bool, len(w.Tasks))
	for _, task := range w.Tasks {
		key := strings.ToUpper(strings.TrimSpace(task.ID))
		if key == "" || seen[key] {
			continue
		}
		first, last := -1, -1
		for i, d := range w.Days {
			if d.Date >= task.StartDate && d.Date <= task.EndDate {
				if first < 0 {
					first = i
				}
				last = i
			}
		}
		if first < 0 {
			continue
		}
		seen[key] = true
		bars = append(bars, ganttBar{
			Task:     task,
			StartCol: first,
			EndCol:   last,
		})
	}
	slices.SortStableFunc(bars, func(a, b ganttBar) int {
		if c := cmp.Compare(a.StartCol, b.StartCol); c != 0 {
			return c
		}
		if c := cmp.Compare(b.EndCol-b.StartCol, a.EndCol-a.StartCol); c != 0 {
			return c
		}
		return cmp.Compare(a.Task.ID, b.Task.ID)
	})
	var laneEnds []int
	for i := range bars {
		placed := -1
		for lane, end := range laneEnds {
			if end < bars[i].StartCol {
				placed = lane
				laneEnds[lane] = bars[i].EndCol
				break
			}
		}
		if placed < 0 {
			placed = len(laneEnds)
			laneEnds = append(laneEnds, bars[i].EndCol)
		}
		bars[i].Lane = placed
	}
	return bars, len(laneEnds)
}

func ganttWorldSize(w *workload) (float32, float32) {
	days := 1
	if w != nil && len(w.Days) > 0 {
		days = len(w.Days)
	}
	_, lanes := layoutGanttBars(w)
	if lanes < 1 {
		lanes = 1
	}
	worldW := ganttLabelW + float32(days)*ganttDayWidth(w)
	headerH := ganttDateH + 3*ganttMetricH
	worldH := headerH + ganttBodyPadY + float32(lanes)*ganttLaneH + 20
	if worldH < 416 {
		worldH = 416
	}
	if worldW > godeplugin.MaxCanvasWorld {
		worldW = godeplugin.MaxCanvasWorld
	}
	if worldH > godeplugin.MaxCanvasWorld {
		worldH = godeplugin.MaxCanvasWorld
	}
	return worldW, worldH
}

func buildWorkloadGanttScene(w *workload, req godeplugin.CanvasRequest) godeplugin.CanvasScene {
	worldW, worldH := ganttWorldSize(w)
	b := godeplugin.NewCanvasBuilder()
	headerH := ganttDateH + 3*ganttMetricH

	// Outer canvas card frame
	b.Rect(0, 0, worldW, worldH, 8, "theme:bg", "theme:border", 1, false)
	if w == nil || len(w.Days) == 0 {
		b.Text(16, 40, "当前周期没有工作日排期。", 13, worldW-32, false, "center", "theme:textMuted")
		ops, hits := b.Build()
		return godeplugin.CanvasScene{
			SessionID: req.SessionID, ViewID: req.ViewID, NodeID: req.NodeID,
			Revision: req.Revision, ViewVersion: req.ViewVersion, SceneVersion: req.SceneVersion,
			Ops: ops, HitRegions: hits,
		}
	}

	dayW := ganttDayWidth(w)
	bars, lanes := layoutGanttBars(w)

	// Left fixed header & body sidebar
	b.Rect(0, 0, ganttLabelW, worldH, 0, "theme:surface", "", 0, false)
	leftLabels := []struct {
		label string
		y     float32
		h     float32
	}{
		{"日期", 0, ganttDateH},
		{"计划工时", ganttDateH, ganttMetricH},
		{"剩余工时", ganttDateH + ganttMetricH, ganttMetricH},
		{"可用工时", ganttDateH + 2*ganttMetricH, ganttMetricH},
	}
	for _, row := range leftLabels {
		b.Text(14, row.y+(row.h-16)/2, row.label, 13, ganttLabelW-22, false, "left", "theme:textMuted")
		b.Line(0, row.y+row.h, worldW, row.y+row.h, "theme:border", 1, false, false)
	}
	b.Text(14, headerH+ganttBodyPadY+12, "任务排期", 13, ganttLabelW-22, false, "left", "theme:textMuted")
	b.Line(ganttLabelW, 0, ganttLabelW, worldH, "theme:border", 1, false, false)

	weekdays := [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	for i, d := range w.Days {
		colX := ganttLabelW + float32(i)*dayW
		isToday := d.Date == w.Today

		// Full-height column background & vertical divider
		if isToday {
			b.Rect(colX, 0, dayW, worldH, 0, "#3b82f618", "", 0, false)
			b.Line(colX, 0, colX, worldH, "theme:accent", 1.5, false, false)
		} else if i > 0 {
			b.Line(colX, 0, colX, worldH, "theme:border", 1, false, false)
		}

		// Date header cell (clickable -> drill down to that day!)
		dayLabel := d.Date
		dayNum := ""
		if t, err := time.Parse(time.DateOnly, d.Date); err == nil {
			dayLabel = fmt.Sprintf("%s %s", weekdays[t.Weekday()], t.Format("01/02"))
			dayNum = fmt.Sprintf("%d", t.Day())
		}
		if isToday && dayNum != "" {
			b.Text(colX+8, (ganttDateH-17)/2, dayLabel+" · 今天", 13.5, dayW-16, true, "center", "theme:accent")
		} else {
			b.Text(colX+8, (ganttDateH-17)/2, dayLabel, 13, dayW-16, true, "center", "theme:text")
		}
		dayHitID := "day:" + d.Date
		if godeplugin.ValidSurfaceID(dayHitID) {
			tip := truncateUTF8Bytes(fmt.Sprintf("%s（计划 %s / 可用 %s）· 点击查看当日排期", dayLabel, workloadPlanned(d.Planned, d.Incomplete), workloadHours(d.Capacity)), 256)
			b.HitBox(dayHitID, colX+1, 1, dayW-2, ganttDateH-2, "pointer", "theme:accent", tip, false)
		}

		// Row 1: 计划工时
		excess := workloadExcess(d)
		planY := ganttDateH
		planFill := ""
		planColor := "theme:text"
		if excess > 0 {
			planFill = "#ef444426"
			planColor = "theme:error"
		} else if d.Planned > 0 {
			planFill = "#22c55e1c"
			planColor = "theme:text"
		} else {
			planColor = "theme:textMuted"
		}
		if planFill != "" {
			b.Rect(colX+1, planY+1, dayW-2, ganttMetricH-2, 0, planFill, "", 0, false)
		}
		b.Text(colX+6, planY+(ganttMetricH-17)/2, workloadPlanned(d.Planned, d.Incomplete), 13.5, dayW-12, true, "center", planColor)

		// Row 2: 剩余工时
		remY := ganttDateH + ganttMetricH
		remFill := ""
		remColor := "theme:success"
		remText := ""
		if d.Capacity == 0 {
			remText = "休息日"
			remColor = "theme:textMuted"
		} else if excess > 0 {
			remFill = "#ef444426"
			remColor = "theme:error"
			remText = "-" + workloadPlanned(excess, d.Incomplete)
		} else {
			remFill = "#22c55e1c"
			remText = workloadBalance(d.Capacity-d.Planned, d.Incomplete)
		}
		if remFill != "" {
			b.Rect(colX+1, remY+1, dayW-2, ganttMetricH-2, 0, remFill, "", 0, false)
		}
		b.Text(colX+6, remY+(ganttMetricH-17)/2, remText, 13.5, dayW-12, true, "center", remColor)

		// Row 3: 可用工时
		capY := ganttDateH + 2*ganttMetricH
		b.Text(colX+6, capY+(ganttMetricH-16)/2, workloadHours(d.Capacity), 12.5, dayW-12, false, "center", "theme:textMuted")
	}

	// Re-draw horizontal dividers cleanly over metric cells
	for _, y := range []float32{ganttDateH, ganttDateH + ganttMetricH, ganttDateH + 2*ganttMetricH, headerH} {
		b.Line(0, y, worldW, y, "theme:border", 1, false, false)
	}

	// Task Gantt bars
	if len(bars) == 0 {
		b.Text(ganttLabelW+16, headerH+ganttBodyPadY+24, "当前周期内暂无已排期任务", 13.5, worldW-ganttLabelW-32, false, "center", "theme:textMuted")
	} else {
		for _, bar := range bars {
			key := strings.ToUpper(strings.TrimSpace(bar.Task.ID))
			barX := ganttLabelW + float32(bar.StartCol)*dayW + 8
			barW := float32(bar.EndCol-bar.StartCol+1)*dayW - 16
			if barW < 48 {
				barW = 48
			}
			barY := headerH + ganttBodyPadY + float32(bar.Lane)*ganttLaneH + (ganttLaneH-ganttBarH)/2

			fill := "theme:surface"
			stroke := "theme:border"
			dotColor := "theme:textMuted"
			switch bar.Task.Tone {
			case "accent":
				fill = "#3b82f626"
				stroke = "theme:accent"
				dotColor = "theme:accent"
			case "ok":
				fill = "#22c55e22"
				stroke = "theme:success"
				dotColor = "theme:success"
			}

			b.Rect(barX, barY, barW, ganttBarH, 7, fill, stroke, 1, false)
			b.ClipPush(barX+1, barY+1, barW-2, ganttBarH-2, 6)
			b.Circle(barX+14, barY+ganttBarH/2, 4, dotColor, "", 0)

			hoursText := workloadPlanned(bar.Task.Hours, bar.Task.Incomplete)
			hoursW := float32(48)
			titleX := barX + 24
			titleW := barW - 24 - hoursW - 10
			if titleW < 24 {
				titleW = barW - 28
			}
			title := strings.TrimSpace(bar.Task.Title)
			if title == "" {
				title = key
			}
			b.Text(titleX, barY+(ganttBarH-17)/2, title, 13, titleW, false, "left", "theme:text")
			if barW >= 80 {
				b.Text(barX+barW-hoursW-8, barY+(ganttBarH-16)/2, hoursText, 12.5, hoursW, true, "right", "theme:textMuted")
			}
			b.ClipPop()

			hitID := "task:" + key
			if godeplugin.ValidSurfaceID(hitID) {
				tip := fmt.Sprintf("%s · %s\n排期 %s ~ %s · 本期 %s · 点击跳转 Jira 工作台",
					key, title, bar.Task.StartDate, bar.Task.EndDate, hoursText)
				if bar.Task.Detail != "" {
					tip += "\n" + bar.Task.Detail
				}
				b.HitBox(hitID, barX, barY, barW, ganttBarH, "pointer", "theme:accent", truncateUTF8Bytes(tip, 256), false)
			}
		}
		_ = lanes
	}

	ops, hits := b.Build()
	return godeplugin.CanvasScene{
		SessionID:    req.SessionID,
		ViewID:       req.ViewID,
		NodeID:       req.NodeID,
		Revision:     req.Revision,
		ViewVersion:  req.ViewVersion,
		SceneVersion: req.SceneVersion,
		Ops:          ops,
		HitRegions:   hits,
	}
}
