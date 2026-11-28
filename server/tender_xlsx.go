//nolint:goconst // Labels map the public list values to workbook text.
package server

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/language"
	"golang.org/x/text/message"

	"git.limits.run/ksg/ai_forge/backend/entities"
	manager "git.limits.run/ksg/ai_forge/backend/manager/procurement"
	"git.limits.run/ksg/ai_forge/backend/service/procurement/listing"
)

const tenderExportSheet = "Заявки"

//nolint:gochecknoglobals // These lookups mirror the fixed list labels in the frontend.
var tenderExportVendorLabels = map[string]string{
	"astra_rusbitech": "Astra / РусБИТех", "contentai": "ContentAI", "cryptopro": "КриптоПро",
	"cyberprotect": "Киберпротект", "drweb": "Dr.Web", "kaspersky": "Kaspersky", "pro32": "Pro32",
	"usergate": "UserGate", "yandex": "Яндекс", "basalt_spo": "Базальт СПО",
	"positive_technologies": "Positive Technologies", "redsoft": "Ред Софт", "other": "Другой",
}

//nolint:gochecknoglobals // These lookups mirror the fixed list labels in the frontend.
var tenderExportStatusLabels = map[string]string{
	"processing": "В обработке", "new": "Новая", "excluded": "Исключена", "quote_ready": "КП готово",
	"submitted": "Подана", "won": "Выиграна", "lost": "Проиграна", "declined": "Отклонена",
}

func tenderWorkbook(ctx context.Context, rows []manager.TenderExportRow, includeProducts bool) ([]byte, error) {
	return tenderWorkbookWithSheetLimit(ctx, rows, excelize.TotalRows-1, includeProducts)
}

func tenderWorkbookWithSheetLimit(
	ctx context.Context, rows []manager.TenderExportRow, rowsPerSheet int, includeProducts bool,
) ([]byte, error) {

	book := excelize.NewFile()
	defer func() { _ = book.Close() }()
	book.SetZipWriter(func(w io.Writer) excelize.ZipWriter {
		return zip.NewWriter(tenderZipDestination{ctx: ctx, writer: w})
	})
	if err := book.SetSheetName("Sheet1", tenderExportSheet); err != nil {
		return nil, fmt.Errorf("naming tender export sheet: %w", err)
	}
	style, err := book.NewStyle(&excelize.Style{Font: &excelize.Font{Bold: true}})
	if err != nil {
		return nil, fmt.Errorf("styling tender export header: %w", err)
	}
	if err = writeTenderExportSheets(ctx, book, rows, rowsPerSheet, style, includeProducts); err != nil {
		return nil, err
	}
	buffer, err := book.WriteToBuffer()
	if err != nil {
		return nil, fmt.Errorf("serializing tender workbook: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func writeTenderExportSheets(
	ctx context.Context,
	book *excelize.File,
	rows []manager.TenderExportRow,
	rowsPerSheet, style int,
	includeProducts bool,
) error {

	printer := message.NewPrinter(language.Russian)
	if len(rows) == 0 {
		return writeTenderExportSheet(ctx, book, tenderExportSheet, style, nil, printer, includeProducts)
	}
	// Excel reserves one row per sheet for the headers.
	for sheetIndex, start := 0, 0; start < len(rows); sheetIndex, start = sheetIndex+1, start+rowsPerSheet {
		sheet := tenderExportSheet
		if sheetIndex > 0 {
			sheet += " " + strconv.Itoa(sheetIndex+1)
			if _, err := book.NewSheet(sheet); err != nil {
				return fmt.Errorf("adding tender export sheet: %w", err)
			}
		}
		batch := rows[start:min(len(rows), start+rowsPerSheet)]
		if err := writeTenderExportSheet(ctx, book, sheet, style, batch, printer, includeProducts); err != nil {
			return err
		}
	}
	return nil
}

func writeTenderExportSheet(
	ctx context.Context,
	book *excelize.File,
	sheet string,
	style int,
	rows []manager.TenderExportRow,
	printer *message.Printer,
	includeProducts bool,
) error {

	if err := ctx.Err(); err != nil {
		return err
	}
	stream, err := book.NewStreamWriter(sheet)
	if err != nil {
		return fmt.Errorf("opening tender export sheet: %w", err)
	}
	if err = stream.SetPanes(&excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2"}); err != nil {
		return fmt.Errorf("freezing tender export header: %w", err)
	}
	widths := []float64{18, 48, 18, 30, 18, 18, 18, 18, 18}
	if includeProducts {
		widths = append(widths, 18)
	}
	for i, width := range widths {
		if err = stream.SetColWidth(i+1, i+1, width); err != nil {
			return fmt.Errorf("setting tender export column width: %w", err)
		}
	}
	header := []any{"Балл", "Номер и название", "Вендор", "Заказчик", "Площадка", "Срок подачи", "НМЦ", "ЦКП", "Статус"}
	if includeProducts {
		header = append(header, "Товары")
	}
	if err = stream.SetRow("A1", header, excelize.RowOpts{StyleID: style}); err != nil {
		return fmt.Errorf("writing tender export header: %w", err)
	}
	for i, row := range rows {
		if err = ctx.Err(); err != nil {
			return err
		}
		cells := tenderExportCells(row, printer)
		if includeProducts {
			cells = append(cells, tenderExportProductLabel(row.ProductState))
		}
		if err = stream.SetRow("A"+strconv.Itoa(i+2), cells); err != nil {
			return fmt.Errorf("writing tender export row: %w", err)
		}
	}
	if err = stream.Flush(); err != nil {
		return fmt.Errorf("flushing tender export sheet: %w", err)
	}
	return nil
}

func tenderExportProductLabel(state entities.TenderProductState) string {
	switch state {
	case entities.TenderProductsFound:
		return "Найдены"
	case entities.TenderProductsNotFound:
		return "Не найдены"
	case entities.TenderProductsReview:
		return "Проверка"
	case entities.TenderProductsNotCalculated:
	}
	return "Не рассчитан"
}

func tenderExportCells(row manager.TenderExportRow, printer *message.Printer) []any {
	score := "—"
	if row.Score != nil {
		score = strconv.Itoa(*row.Score)
	}
	vendors := make([]string, len(row.Vendors))
	for i, vendor := range row.Vendors {
		vendors[i] = tenderExportVendorLabels[vendor]
	}
	offer := ""
	if row.OfferRub != nil {
		offer = tenderExportRub(printer, row.OfferRub, "known")
	}
	return []any{
		score,
		row.Number + " " + row.Title,
		strings.Join(vendors, ", "),
		row.Customer,
		listing.SourceLabel(row.Source),
		tenderMoscowTime(
			row.Deadline,
		).Format("02.01.2006 15:04"),
		tenderExportRub(printer, row.NMC.AmountRub, row.NMC.State),
		offer,
		tenderExportStatusLabels[row.Status],
	}
}

func tenderExportRub(printer *message.Printer, amount *float64, state string) string {
	if state == "absent" || amount == nil || *amount <= 0 {
		return "нет НМЦ"
	}
	rounded := *amount
	// The frontend formats the shortest decimal representation and rounds half up.
	_, fraction, _ := strings.Cut(strconv.FormatFloat(rounded, 'f', -1, 64), ".")
	if len(fraction) > 2 {
		cents := int(fraction[0]-'0')*10 + int(fraction[1]-'0')
		if fraction[2] >= '5' {
			cents++
		}
		rounded = math.Floor(rounded) + float64(cents)/100
	}
	value := printer.Sprintf("%.2f", rounded)
	value = strings.ReplaceAll(strings.ReplaceAll(value, "\u00a0", " "), "\u202f", " ")
	value = strings.TrimRight(strings.TrimRight(value, "0"), ",") + " ₽"
	if state == "unverified" {
		value += " (не подтверждена)"
	}
	return value
}

func tenderMoscowTime(value time.Time) time.Time {
	return value.In(time.FixedZone("", 3*60*60))
}

type tenderZipDestination struct {
	ctx    context.Context
	writer io.Writer
}

func (w tenderZipDestination) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.writer.Write(p)
}
