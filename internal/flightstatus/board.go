package flightstatus

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
	"golang.org/x/text/encoding/charmap"
)

// NorilskBoard — адаптер онлайн-табло аэропорта Алыкель (Bitrix-компонент,
// отдаёт готовую HTML-таблицу в Windows-1251 на POST data=arr).
type NorilskBoard struct {
	url  string
	hc   *http.Client
	mode BoardMode
}

// BoardMode выбирает раздел официального табло.
type BoardMode string

// Разделы табло аэропорта; All включает оба направления.
const (
	BoardArrivals   BoardMode = "arr"
	BoardDepartures BoardMode = "dep"
	BoardAll        BoardMode = "all"
)

// NewNorilskBoard создаёт адаптер табло по URL AJAX-эндпоинта.
func NewNorilskBoard(url string, mode BoardMode) *NorilskBoard {
	return &NorilskBoard{url: url, mode: mode, hc: &http.Client{Timeout: 10 * time.Second}}
}

// Arrivals читает выбранный раздел. Для синхронизации заявок используется только BoardArrivals.
func (b *NorilskBoard) Arrivals(ctx context.Context) ([]Arrival, error) {
	if b.mode != BoardArrivals && b.mode != BoardDepartures && b.mode != BoardAll {
		return nil, fmt.Errorf("invalid board mode")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.url, strings.NewReader("data="+string(b.mode)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := b.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("board request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("board status %d", resp.StatusCode)
	}
	const maxBody = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("board response too large")
	}
	// Живой Bitrix-эндпоинт использует Windows-1251; UTF-8 тоже принимаем.
	if !utf8.Valid(body) {
		body, err = charmap.Windows1251.NewDecoder().Bytes(body)
		if err != nil {
			return nil, fmt.Errorf("board encoding: %w", err)
		}
	}
	return parseArrivals(string(body), time.Now())
}

var (
	reRow   = regexp.MustCompile(`(?is)<tr[^>]*>(.*?)</tr>`)
	reCell  = regexp.MustCompile(`(?is)<td[^>]*>(.*?)</td>`)
	reTable = regexp.MustCompile(`(?is)<table\b[^>]*>.*?</table>`)
	// Источник заменяет пустой раздел заголовком; в «all» оба заголовка идут подряд.
	// Принимаем только известные сообщения целиком, чтобы не скрыть страницу ошибки.
	reEmptyBoard = regexp.MustCompile(`(?is)^\s*(?:<h3>\s*В ближайшее время (?:прибывающих рейсов|отправлений) не ожидается\s*(?:<br\s*/?>)?\s*</h3>\s*)+$`)
)

// parseArrivals разбирает HTML-таблицу табло в строки прилётов. Чистая функция:
// now задаёт год для дат без года. Направление задаёт запрос, а не статус:
// «Вылетел» встречается и в разделе прилётов.
func parseArrivals(body string, now time.Time) ([]Arrival, error) {
	if !reTable.MatchString(body) {
		if reEmptyBoard.MatchString(body) {
			return nil, nil
		}
		return nil, fmt.Errorf("board response has no table")
	}
	var out []Arrival
	for _, row := range reRow.FindAllStringSubmatch(body, -1) {
		cellMatches := reCell.FindAllStringSubmatch(row[1], -1)
		if len(cellMatches) < 4 {
			continue
		}
		cells := make([]string, len(cellMatches))
		for i, c := range cellMatches {
			cells[i] = cleanCell(c[1])
		}

		status, _ := statusFromBoard(cells[0])
		airline, number, ok := splitFlight(cells[1])
		if !ok {
			continue
		}
		a := Arrival{Airline: airline, Number: number, Origin: cells[2], Status: status, SourceStatus: cells[0]}
		if sched, err := parseBoardTime(cells[3], now); err == nil {
			a.Scheduled = sched
		}
		if len(cells) >= 5 {
			if est, err := parseBoardTime(cells[4], now); err == nil {
				a.Estimated = &est
				// Новое время позже планового → задержка.
				if a.Status == models.FlightScheduled && !a.Scheduled.IsZero() && est.After(a.Scheduled) {
					a.Status = models.FlightDelayed
				}
			}
		}
		out = append(out, a)
	}
	return out, nil
}

// cleanCell снимает HTML-сущности, неразрывные пробелы и обрезает.
func cleanCell(s string) string {
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, " ", " ")
	return strings.TrimSpace(s)
}

// splitFlight делит «С7 2581» на нормализованный код и номер.
func splitFlight(s string) (airline, number string, ok bool) {
	fields := strings.Fields(s)
	if len(fields) < 2 {
		return "", "", false
	}
	return normalizeAirline(fields[0]), fields[1], true
}

// statusFromBoard сопоставляет русский статус табло с нашим enum.
// «Не прилетел» — ещё в пути/ожидается, не отмена (решение №17: отмена — только
// явным статусом). «Вылетел» и «Не вылетел» — рейс ещё не прибыл.
// Неизвестный статус показываем в табло, но не записываем в БД.
func statusFromBoard(raw string) (models.FlightStatus, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(s, "не прилет"):
		return models.FlightScheduled, true
	case strings.Contains(s, "прилет"):
		return models.FlightLanded, true
	case strings.Contains(s, "задерж"):
		return models.FlightDelayed, true
	case strings.Contains(s, "отмен"):
		return models.FlightCancelled, true
	case strings.Contains(s, "вылетел"):
		return models.FlightScheduled, true
	default:
		return "", false
	}
}

// carrierAliases — как табло пишет коды перевозчиков вопреки IATA.
// «С7» на табло — кириллическая С (U+0421), означает S7.
var carrierAliases = map[string]string{
	"С7": "S7",
}

// cyrToLat — кириллические буквы-гомоглифы латиницы для нормализации кодов.
var cyrToLat = map[rune]rune{
	'А': 'A', 'В': 'B', 'Е': 'E', 'К': 'K', 'М': 'M', 'Н': 'H',
	'О': 'O', 'Р': 'P', 'С': 'C', 'Т': 'T', 'У': 'Y', 'Х': 'X',
}

// normalizeAirline приводит код перевозчика к латинице: сперва явные алиасы
// (С7→S7), затем общая замена гомоглифов — иначе кириллица не сойдётся с рейсом,
// заведённым латиницей (классический тихий баг).
func normalizeAirline(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if canon, ok := carrierAliases[s]; ok {
		return canon
	}
	var b strings.Builder
	for _, r := range s {
		if lat, ok := cyrToLat[r]; ok {
			b.WriteRune(lat)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ruMonths — родительный падеж русских месяцев (как на табло: «19 июля»).
var ruMonths = map[string]time.Month{
	"января": time.January, "февраля": time.February, "марта": time.March,
	"апреля": time.April, "мая": time.May, "июня": time.June,
	"июля": time.July, "августа": time.August, "сентября": time.September,
	"октября": time.October, "ноября": time.November, "декабря": time.December,
}

// parseBoardTime разбирает местное время табло без года («19 июля 07:25»).
// Год берётся из now с поправкой на край года (декабрь↔январь).
func parseBoardTime(s string, now time.Time) (time.Time, error) {
	fields := strings.Fields(s)
	if len(fields) < 3 {
		return time.Time{}, fmt.Errorf("не время: %q", s)
	}
	day, err := strconv.Atoi(fields[0])
	if err != nil {
		return time.Time{}, fmt.Errorf("день: %q", fields[0])
	}
	month, ok := ruMonths[strings.ToLower(fields[1])]
	if !ok {
		return time.Time{}, fmt.Errorf("месяц: %q", fields[1])
	}
	hm := strings.Split(fields[2], ":")
	if len(hm) != 2 {
		return time.Time{}, fmt.Errorf("часы: %q", fields[2])
	}
	hh, err1 := strconv.Atoi(hm[0])
	mm, err2 := strconv.Atoi(hm[1])
	if err1 != nil || err2 != nil {
		return time.Time{}, fmt.Errorf("часы: %q", fields[2])
	}

	t := time.Date(now.In(krat).Year(), month, day, hh, mm, 0, 0, krat)
	// Дата без года: если получилось далеко от now — сдвигаем год через границу.
	const halfYear = 183 * 24 * time.Hour
	if t.Sub(now) > halfYear {
		t = t.AddDate(-1, 0, 0)
	} else if now.Sub(t) > halfYear {
		t = t.AddDate(1, 0, 0)
	}
	return t.UTC(), nil
}
