package xlsx

import (
	"context"
	"encoding/xml"
)

// A worksheet's structured table can mirror headers, computed columns and
// totals in a separate package part. Only ordinary body cells are independent
// of that definition. Never rewrite the table part itself.
func (b *book) protectTable(ctx context.Context, sheet *worksheet, name string) error {
	raw, err := b.read(ctx, name)
	if err != nil {
		return err
	}
	var lo, hi coord
	col := 0
	err = walk(ctx, raw, "table", mainNS, func(p xmlPath, t xml.Token) error {
		e, ok := t.(xml.StartElement)
		if !ok {
			return nil
		}
		switch {
		case p.is("table"):
			lo, hi, ok = parseBounds(attr(e, "ref"))
			if !ok {
				return unsupported("Invalid structured table on %s", sheet.name)
			}
			if kind := attr(e, "tableType"); kind != "" && kind != "worksheet" {
				b.restrict("工作簿包含外部数据表")
			}
			switch attr(e, "headerRowCount") {
			case "0":
			case "", "1":
				if err := sheet.lockRegion(lo, coord{lo.row, hi.col}, "结构化表格的列名只读", false); err != nil {
					return err
				}
			default:
				b.restrict("无法确定结构化表格的表头范围")
			}
			switch attr(e, "totalsRowCount") {
			case "", "0", "1":
				if attr(e, "totalsRowCount") == "1" || truth(attr(e, "totalsRowShown")) {
					return sheet.lockRegion(coord{hi.row, lo.col}, hi, "结构化表格的汇总行只读", false)
				}
			default:
				b.restrict("无法确定结构化表格的汇总范围")
			}
		case p.is("table", "tableColumns", "tableColumn"):
			col++
			if col > hi.col-lo.col+1 {
				return unsupported("Too many columns in a structured table")
			}
		case p.is("table", "tableColumns", "tableColumn", "calculatedColumnFormula"),
			p.is("table", "tableColumns", "tableColumn", "xmlColumnPr"):
			n := lo.col + col - 1
			return sheet.lockRegion(coord{lo.row, n}, coord{hi.row, n}, "结构化表格的计算列或映射列只读", false)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if col != hi.col-lo.col+1 {
		b.restrict("结构化表格的列定义不完整")
	}
	return nil
}
