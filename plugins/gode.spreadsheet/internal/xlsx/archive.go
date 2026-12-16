package xlsx

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const (
	maxParts       = 4096
	maxExpanded    = 256 << 20
	maxXML         = 96 << 20
	maxSheets      = 256
	maxCells       = 1_000_000
	maxRowsIndexed = 1_048_576
)

type Provider struct{}

type book struct {
	source                 gp.Snapshot
	zip                    *zip.Reader
	files                  map[string]*zip.File
	session                string
	reason                 string
	mainName               string
	main                   []byte
	calc                   span
	calcAt                 int
	mainPrefix             string
	shared                 []sharedString
	sharedName             string
	sharedXML              []byte
	sharedTag              span
	chain, mainRels        string
	output                 []byte
	formats                []string
	date1904               bool
	formulas, uncalculated bool
	sheets                 []*worksheet
	sheetNames             map[string]bool
	initial                int
	cellCount, rowCount    int

	views    map[string]*bookView
	edits    map[key]value
	revision uint64
	moves    []action
	cursor   int
	frontier string
}

func (Provider) Open(ctx context.Context, req gp.OpenRequest, src gp.Snapshot) (gp.Session, gp.State, error) {
	if err := ctx.Err(); err != nil {
		return nil, gp.State{}, err
	}
	if req.Source == nil || req.Source.Kind != "bytes" || !strings.EqualFold(path.Ext(req.Source.Name), ".xlsx") || src == nil || req.Mode != "edit" && req.Mode != "read" {
		return nil, gp.State{}, unsupported("Expected an XLSX byte snapshot")
	}
	if src.Size() < 0 || src.Size() > gp.MaxDocumentBytes {
		return nil, gp.State{}, limit("XLSX file exceeds 64 MiB")
	}
	b := &book{source: src, session: req.SessionID, frontier: "original", views: map[string]*bookView{}, edits: map[key]value{}}
	if req.Mode == "read" {
		b.reason = "文件以只读方式打开"
	}
	if err := b.open(ctx); err != nil {
		return nil, gp.State{}, err
	}
	return b, b.state(), nil
}

func (b *book) restrict(why string) {
	if b.reason == "" {
		b.reason = why
	}
}

func (b *book) open(ctx context.Context) error {
	z, err := zip.NewReader(b.source, b.source.Size())
	if err != nil {
		return unsupported("无法打开加密、损坏或非 XLSX 文件")
	}
	if len(z.File) > maxParts {
		return limit("Too many XLSX package parts")
	}
	b.zip = z
	b.files = make(map[string]*zip.File, len(z.File))
	names := map[string]bool{}
	var total uint64
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		lower := strings.ToLower(name)
		if !utf8.ValidString(name) || name == "" || name == "." || name == ".." || path.Clean(name) != name || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") || strings.ContainsAny(name, ":\\\x00") || names[lower] {
			return unsupported("Invalid or ambiguous XLSX part name")
		}
		names[lower] = true
		if f.Flags&1 != 0 {
			return unsupported("不支持加密工作簿")
		}
		if f.UncompressedSize64 > maxExpanded-total {
			return limit("Expanded XLSX exceeds 256 MiB")
		}
		total += f.UncompressedSize64
		if f.FileInfo().IsDir() {
			continue
		}
		if !f.Mode().IsRegular() {
			return unsupported("Invalid XLSX part type")
		}
		b.files[name] = f
		switch {
		case strings.Contains(lower, "vbaproject"), strings.Contains(lower, "/macrosheets/"), strings.Contains(lower, "activex/"):
			return unsupported("不支持宏或活动控件工作簿")
		case strings.HasPrefix(lower, "_xmlsignatures/"):
			b.restrict("工作簿具有数字签名")
		case strings.HasPrefix(lower, "xl/charts/"), strings.HasPrefix(lower, "xl/pivottables/"), strings.HasPrefix(lower, "xl/pivotcache/"), strings.HasPrefix(lower, "xl/embeddings/"), strings.HasPrefix(lower, "xl/slicers/"):
			b.restrict("工作簿含图表、数据透视表或嵌入对象")
		case strings.HasPrefix(lower, "xl/externallinks/"), lower == "xl/connections.xml", strings.HasPrefix(lower, "xl/querytables/"):
			b.restrict("工作簿含外部数据或连接")
		}
	}
	// Validate package relationships without extracting any file, fetching
	// a URL, evaluating a formula or following an external relationship.
	all := map[string]map[string]relationship{}
	totalRefs := 0
	for _, f := range z.File {
		if !strings.HasSuffix(strings.ToLower(f.Name), ".rels") {
			continue
		}
		raw, err := b.read(ctx, f.Name)
		if err != nil {
			return err
		}
		rels, err := b.relationships(ctx, f.Name, raw)
		if err != nil {
			return err
		}
		totalRefs += len(rels)
		if totalRefs > 100000 {
			return limit("Too many XLSX relationships")
		}
		all[f.Name] = rels
	}
	b.mainName, err = targetFor(all["_rels/.rels"], "officeDocument", true)
	if err != nil {
		return err
	}
	b.main, err = b.read(ctx, b.mainName)
	if err != nil {
		return err
	}
	b.mainRels = relationshipPart(b.mainName)
	rels := all[b.mainRels]
	if rels == nil {
		return unsupported("Missing workbook relationships")
	}
	b.chain, err = targetFor(rels, "calcChain", false)
	if err != nil {
		return err
	}
	if b.chain != "" && b.files[b.chain] == nil {
		return unsupported("Missing calculation chain")
	}
	if err = b.checkContent(ctx, rels); err != nil {
		return err
	}
	if b.chain != "" {
		// Only a dedicated, unshared calculation part may be invalidated
		// on formula edits. Never trust a relationship type in isolation.
		for name, links := range all {
			for _, link := range links {
				if link.target == b.chain && (name != b.mainRels || link.kind != "calcChain") {
					return unsupported("Ambiguous calculation chain target")
				}
			}
		}
	}
	if err = b.loadTables(ctx, rels); err != nil {
		return err
	}
	if err = b.readWorkbook(ctx, all); err != nil {
		return err
	}
	// Unknown records are copied verbatim. Verify their CRC and length as
	// well, so a partially corrupt input can never be saved as a valid edit.
	known := map[string]bool{"[Content_Types].xml": true, b.mainName: true, b.sharedName: true}
	for _, s := range b.sheets {
		known[s.part] = true
	}
	for _, f := range z.File {
		if f.FileInfo().IsDir() || known[f.Name] || all[f.Name] != nil {
			continue
		}
		if err = copyPart(ctx, f, io.Discard); err != nil {
			return err
		}
	}
	return ctx.Err()
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p[:min(len(p), 64<<10)])
}

func copyPart(ctx context.Context, f *zip.File, out io.Writer) error {
	reader, err := f.Open()
	if err != nil {
		return unsupported("Cannot open workbook part %s", f.Name)
	}
	defer reader.Close()
	n, err := io.Copy(out, io.LimitReader(contextReader{ctx, reader}, int64(f.UncompressedSize64)+1))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || uint64(n) != f.UncompressedSize64 {
		return unsupported("Corrupt workbook part %s", f.Name)
	}
	return nil
}

func (b *book) read(ctx context.Context, name string) ([]byte, error) {
	f := b.files[name]
	if f == nil {
		return nil, unsupported("Missing workbook part %s", name)
	}
	if f.UncompressedSize64 > maxXML {
		return nil, limit("Workbook XML exceeds 96 MiB")
	}
	var out bytes.Buffer
	out.Grow(int(f.UncompressedSize64))
	if err := copyPart(ctx, f, &out); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

type relationship struct{ kind, target string }

func relationshipPart(part string) string {
	return path.Join(path.Dir(part), "_rels", path.Base(part)+".rels")
}

func relationshipID(e xml.StartElement) string {
	for _, a := range e.Attr {
		if a.Name.Local == "id" && (a.Name.Space == officeNS || a.Name.Space == strictOfficeNS) {
			return a.Value
		}
	}
	return ""
}

func (b *book) relationships(ctx context.Context, name string, raw []byte) (map[string]relationship, error) {
	rels := map[string]relationship{}
	base := path.Dir(path.Dir(name))
	err := walk(ctx, raw, "Relationships", relsNS, func(p xmlPath, t xml.Token) error {
		el, ok := t.(xml.StartElement)
		if !ok || !p.is("Relationships", "Relationship") {
			return nil
		}
		id, kind, target := attr(el, "Id"), attr(el, "Type"), attr(el, "Target")
		if id == "" || kind == "" || target == "" || rels[id].kind != "" {
			return unsupported("Invalid XLSX relationship")
		}
		if len(rels) >= 65536 {
			return limit("Too many XLSX relationships")
		}
		switch attr(el, "TargetMode") {
		case "External":
			b.restrict("工作簿包含外部链接")
			rels[id] = relationship{"external", ""}
			return nil
		case "", "Internal":
		default:
			return unsupported("Unknown XLSX target mode")
		}
		u, err := url.Parse(target)
		if err != nil || u.IsAbs() || u.Host != "" || u.RawQuery != "" || strings.ContainsAny(u.Path, "\\:\x00") {
			return unsupported("Invalid internal XLSX relationship")
		}
		relative := path.Join(base, u.Path)
		if strings.HasPrefix(u.Path, "/") {
			relative = path.Clean(strings.TrimPrefix(u.Path, "/"))
		}
		if relative == ".." || strings.HasPrefix(relative, "../") || strings.HasPrefix(relative, "/") {
			return unsupported("XLSX relationship escapes the package")
		}
		short := "other"
		for _, ns := range []string{officeNS, strictOfficeNS} {
			if strings.HasPrefix(kind, ns+"/") {
				short = strings.TrimPrefix(kind, ns+"/")
				break
			}
		}
		switch short {
		case "externalLink", "externalLinkPath", "chart", "pivotTable", "pivotCacheDefinition", "connections", "oleObject":
			b.restrict("工作簿含外部链接、图表或嵌入数据")
		case "vbaProject":
			return unsupported("不支持含宏的工作簿")
		}
		rels[id] = relationship{short, relative}
		return nil
	})
	return rels, err
}

func targetFor(rels map[string]relationship, kind string, required bool) (string, error) {
	name := ""
	for _, rel := range rels {
		if rel.kind == kind {
			if name != "" {
				return "", unsupported("Duplicate %s relationship", kind)
			}
			name = rel.target
		}
	}
	if required && name == "" {
		return "", unsupported("Missing %s relationship", kind)
	}
	return name, nil
}

func (b *book) checkContent(ctx context.Context, rels map[string]relationship) error {
	raw, err := b.read(ctx, "[Content_Types].xml")
	if err != nil {
		return err
	}
	types := map[string]string{}
	defaults := map[string]string{}
	err = walk(ctx, raw, "Types", contentNS, func(p xmlPath, t xml.Token) error {
		el, ok := t.(xml.StartElement)
		if !ok {
			return nil
		}
		typ := strings.ToLower(attr(el, "ContentType"))
		if p.is("Types", "Default") {
			ext := strings.ToLower(attr(el, "Extension"))
			if ext == "" || typ == "" || defaults[ext] != "" {
				return unsupported("Invalid default workbook content type")
			}
			if len(defaults) >= maxParts {
				return limit("Too many XLSX content types")
			}
			defaults[ext] = typ
		}
		if p.is("Types", "Override") {
			name, err := url.PathUnescape(attr(el, "PartName"))
			if err != nil || !strings.HasPrefix(name, "/") || typ == "" || types[name] != "" {
				return unsupported("Invalid or ambiguous workbook content type")
			}
			if len(types) >= maxParts {
				return limit("Too many XLSX content types")
			}
			types[name] = typ
		}
		return nil
	})
	if err != nil {
		return err
	}
	const mime = "application/vnd.openxmlformats-officedocument.spreadsheetml."
	// Excelize commonly registers a default VBA MIME type for .bin even
	// when the package contains no binary part. Check each actual member.
	for name := range b.files {
		typ := types["/"+name]
		if typ == "" {
			typ = defaults[strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))]
		}
		switch {
		case strings.Contains(typ, "macroenabled"), strings.Contains(typ, "vbaproject"), strings.Contains(typ, "macrosheet"), strings.Contains(typ, "activex"):
			return unsupported("不支持含宏的工作簿")
		case strings.Contains(typ, "digital-signature"):
			b.restrict("工作簿具有数字签名")
		case strings.Contains(typ, "drawingml.chart"), strings.Contains(typ, "pivotcache"), strings.Contains(typ, "externallink"):
			b.restrict("工作簿含图表、外部数据或数据透视表")
		}
	}
	if types["/"+b.mainName] != mime+"sheet.main+xml" {
		return unsupported("Unsupported Excel workbook format")
	}
	for _, rel := range rels {
		switch rel.kind {
		case "styles", "sharedStrings", "worksheet", "calcChain":
			if types["/"+rel.target] != mime+strings.ToLower(rel.kind)+"+xml" {
				return unsupported("Inconsistent content type for %s", rel.kind)
			}
		}
	}
	return nil
}

func (b *book) readWorkbook(ctx context.Context, links map[string]map[string]relationship) error {
	rels := links[b.mainRels]
	seen := map[string]bool{}
	parts := map[string]bool{}
	var all []*worksheet
	active := 0
	err := walk(ctx, b.main, "workbook", mainNS, func(p xmlPath, t xml.Token) error {
		switch e := t.(type) {
		case xml.StartElement:
			switch {
			case p.is("workbook"):
				b.mainPrefix = p[0].span.prefix(b.main)
			case p.is("workbook", "workbookProtection"), p.is("workbook", "fileSharing"):
				// Some writers emit an empty protection element by default.
				// Explicit locks, passwords and unknown restrictions are binding.
				for _, a := range e.Attr {
					switch a.Name.Local {
					case "lockStructure", "lockWindows", "lockRevision", "readOnlyRecommended":
						if a.Value == "0" || a.Value == "false" || a.Value == "off" {
							continue
						}
					}
					b.restrict("工作簿已保护或限制写入")
				}
			case p.is("workbook", "workbookPr"):
				b.date1904 = truth(attr(e, "date1904"))
			case p.is("workbook", "bookViews", "workbookView"):
				active, _ = strconv.Atoi(attr(e, "activeTab"))
			case p.is("workbook", "calcPr"):
				if b.calc.head != 0 {
					return unsupported("Duplicate calculation properties")
				}
				b.calc = p[len(p)-1].span
				b.uncalculated = attr(e, "calcCompleted") == "0" || attr(e, "calcCompleted") == "false"
			case p.is("workbook", "sheets", "sheet"):
				if len(all) >= maxSheets {
					return limit("Too many worksheets")
				}
				title := attr(e, "name")
				num, err := strconv.ParseUint(attr(e, "sheetId"), 10, 32)
				if err != nil || num == 0 || strings.TrimSpace(title) == "" || seen[strings.ToLower(title)] {
					return unsupported("Invalid or duplicate worksheet")
				}
				id := "s" + strconv.FormatUint(num, 10)
				rel := rels[relationshipID(e)]
				if rel.kind != "worksheet" || parts[rel.target] || parts[id] {
					return unsupported("Unsupported or ambiguous worksheet %s", title)
				}
				parts[rel.target], parts[id], seen[strings.ToLower(title)] = true, true, true
				s := &worksheet{id: id, name: title, part: rel.target}
				all = append(all, s)
				switch attr(e, "state") {
				case "", "visible":
					b.sheets = append(b.sheets, s)
				case "hidden", "veryHidden":
				default:
					return unsupported("Invalid worksheet visibility")
				}
			}
		case xml.EndElement:
			if len(p) == 2 && p[1].name.Space == p[0].name.Space {
				switch e.Name.Local {
				case "sheets", "functionGroups", "externalReferences", "definedNames":
					b.calcAt = p[1].end
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(b.sheets) == 0 || b.calcAt == 0 {
		return unsupported("No visible worksheets")
	}
	// Hidden worksheets remain valid local formula targets.
	b.sheetNames = seen
	seenTables := make(map[string]bool)
	for i, s := range all {
		if i == active {
			for x, shown := range b.sheets {
				if shown == s {
					b.initial = x
				}
			}
		}
		s.raw, err = b.read(ctx, s.part)
		if err != nil {
			return err
		}
		if err = b.parseSheet(ctx, s); err != nil {
			return err
		}
		for _, id := range s.tableIDs {
			link := links[relationshipPart(s.part)][id]
			if link.kind != "table" || seenTables[link.target] {
				return unsupported("Unknown or ambiguous table on %s", s.name)
			}
			seenTables[link.target] = true
			if err = b.protectTable(ctx, s, link.target); err != nil {
				return err
			}
		}
		s.indexRegions()
	}
	return nil
}

func truth(v string) bool { return v == "1" || v == "true" || v == "on" }
