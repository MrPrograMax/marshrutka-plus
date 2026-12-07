package repositories

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/MrPrograMax/marshrutka-plus/internal/models"
)

type duplicateCheckKey struct{}

// WithDuplicateCheck включает предупреждение о похожих заявках; ack подтверждает показанный список.
func WithDuplicateCheck(ctx context.Context, ack string) context.Context {
	return context.WithValue(ctx, duplicateCheckKey{}, ack)
}

// PossibleDuplicates содержит уже существующие заявки и подтверждение их текущего снимка.
type PossibleDuplicates struct {
	Bookings []models.Booking
	Token    string
}

// Error сообщает о необходимости проверить существующие заявки.
func (e *PossibleDuplicates) Error() string { return "possible duplicate bookings" }

func normalizedPhone(s string) string {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
	if len(digits) == 11 && digits[0] == '8' {
		digits = "7" + digits[1:]
	}
	return digits
}

func normalizedName(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

func checkDuplicates(ctx context.Context, tx *sql.Tx, flight int64, b *models.Booking, fingerprint string) error {
	ack, enabled := ctx.Value(duplicateCheckKey{}).(string)
	if !enabled {
		return nil
	}
	bookings, err := flightBookings(ctx, tx, flight)
	if err != nil {
		return err
	}
	warning := &PossibleDuplicates{}
	phone, name := normalizedPhone(b.Phone), normalizedName(b.CustomerName)
	for _, existing := range bookings {
		if (phone != "" && normalizedPhone(existing.Phone) == phone) || (name != "" && normalizedName(existing.CustomerName) == name) {
			warning.Bookings = append(warning.Bookings, existing)
		}
	}
	if len(warning.Bookings) == 0 {
		return nil
	}
	// Подтверждение перестаёт действовать при изменении формы или любой похожей заявки.
	data, err := json.Marshal(struct {
		Request, Key string
		Bookings     []models.Booking
	}{fingerprint, b.RequestKey, warning.Bookings})
	if err != nil {
		return err
	}
	warning.Token = fmt.Sprintf("%x", sha256.Sum256(data))
	if ack == warning.Token {
		return nil
	}
	return warning
}
