package repositories

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

type commandKey struct{}

// WithCommand задаёт идентификатор одной отправки формы, сохраняемый при повторе запроса.
func WithCommand(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, commandKey{}, key)
}

type commandReceipt struct {
	key, hash string
	actor     int64
}

// Вызывается под lockPlanning: квитанция и изменение данных фиксируются вместе.
func readCommand(ctx context.Context, tx *sql.Tx, operation string, payload, result any) (commandReceipt, bool, error) {
	key, _ := ctx.Value(commandKey{}).(string)
	actor, _ := ctx.Value(actorKey{}).(int64)
	c := commandReceipt{key: key, actor: actor}
	if key == "" {
		return c, false, nil // внутренние вызовы и начальное заполнение без HTTP-формы
	}
	data, err := json.Marshal(struct {
		Operation string
		Actor     int64
		Payload   any
	}{operation, actor, payload})
	if err != nil {
		return c, false, err
	}
	c.hash = fmt.Sprintf("%x", sha256.Sum256(data))
	var saved string
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT request_hash,result FROM command_receipts WHERE command_key=$1`, key).Scan(&saved, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	if saved != c.hash {
		return c, false, ErrRequestReused
	}
	return c, true, json.Unmarshal(raw, result)
}

func (c commandReceipt) commit(ctx context.Context, tx *sql.Tx, result any) error {
	if c.key != "" {
		data, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO command_receipts(command_key,request_hash,result,actor_id) VALUES($1,$2,$3,nullif($4,0))`, c.key, c.hash, data, c.actor); err != nil {
			return err
		}
	}
	return tx.Commit()
}
