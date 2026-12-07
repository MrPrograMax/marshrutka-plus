package web

import (
	"regexp"
	"strings"
)

type airlineOption struct {
	Code    string
	Name    string
	Aliases string // варианты названия разделены |, тот же список использует интерфейс
}

// Небольшой ручной справочник; код отсутствующего перевозчика можно ввести вручную.
// Источник кодов: https://www.iata.org/en/about/members/airline-list/ (29.10.2026).
var airlines = []airlineOption{
	{"SU", "Аэрофлот", "Aeroflot"},
	{"Y7", "NordStar", "НордСтар|Таймыр"},
	{"S7", "S7 Airlines", "Сибирь|С7"},
	{"UT", "ЮТэйр", "UTair|Ютэйр"},
	{"U6", "Уральские авиалинии", "Ural Airlines"},
	{"5N", "Smartavia", "Смартавиа"},
	{"N4", "Nordwind", "Нордвинд|Nordwind Airlines|Северный ветер"},
	{"7R", "РусЛайн", "RusLine"},
}

var airlineCode = regexp.MustCompile(`^[A-Z0-9]{2}$`)

func normalizeAirline(value string) (string, bool) {
	value = strings.TrimSpace(value)
	for _, a := range airlines {
		variants := append(strings.Split(a.Aliases, "|"), a.Code, a.Name, a.Name+" · "+a.Code)
		for _, name := range variants {
			if strings.EqualFold(value, name) {
				return a.Code, true
			}
		}
	}
	code := strings.ToUpper(value)
	return code, airlineCode.MatchString(code)
}

// Airlines возвращает варианты и при первом показе формы, и после ошибки валидации.
func (newData) Airlines() []airlineOption { return airlines }
