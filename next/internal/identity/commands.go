package identity

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"os"
	"strings"
	"unicode"

	"github.com/md-riaz/NovaPanel/next/internal/control"
	laravel "go.laravel.com"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/hash"
	"golang.org/x/term"
)

type bootstrapOwner struct{}

func (bootstrapOwner) Name() string { return "owner:bootstrap" }
func (bootstrapOwner) Description() string {
	return "Create the first owner using a password from stdin"
}
func (bootstrapOwner) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "email", Required: true}}
}

func (bootstrapOwner) Run(ctx context.Context, c *console.Console) error {
	email := normalizeEmail(c.Args[0])
	address, err := mail.ParseAddress(email)
	if err != nil || len(email) > 254 || address.Address != email {
		return console.Usagef("Provide an email address without a display name.")
	}
	password, err := readPassword(c)
	if err != nil || len(password) < 12 || len(password) > hash.MaxBytes || strings.TrimSpace(password) == "" {
		return errors.New("provide one nonblank password line of 12 to 72 bytes on stdin")
	}
	hashed, err := hash.Make(ctx, password)
	if err != nil {
		return err
	}
	result, err := db.Exec(ctx, `INSERT INTO identity_owners (id, email, password) VALUES (?, ?, ?)
		ON CONFLICT(id) DO NOTHING`, ownerID, email, hashed)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("the owner is already configured")
	}
	c.Success("Owner created.")
	return nil
}

func readPassword(c *console.Console) (string, error) {
	input := c.Input
	if input == nil {
		input = os.Stdin
	}
	if file, ok := input.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		fmt.Fprint(c.Stderr(), "Owner password: ")
		password, err := term.ReadPassword(int(file.Fd()))
		fmt.Fprintln(c.Stderr())
		return string(password), err
	}
	line, err := bufio.NewReaderSize(input, hash.MaxBytes+3).ReadSlice('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r"), nil
}

type createToken struct{}

func (createToken) Name() string        { return "token:create" }
func (createToken) Description() string { return "Create a scoped API token and print its secret once" }
func (createToken) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "name", Required: true}, {Name: "comma-scopes", Required: true}}
}

func (createToken) Run(ctx context.Context, c *console.Console) error {
	name := strings.TrimSpace(c.Args[0])
	if name == "" || len(name) > 80 || strings.ContainsFunc(name, unicode.IsControl) {
		return console.Usagef("Provide a token name of 1 to 80 bytes without control characters.")
	}
	if c.Verbosity == console.Quiet {
		return console.Usagef("Run without --quiet to receive the one-time secret.")
	}
	scopes := strings.Split(c.Args[1], ",")
	seen := make(map[string]bool, 3)
	for _, scope := range scopes {
		if !validScope(scope) || seen[scope] {
			return console.Usagef("Use distinct comma-separated scopes: sites:read, sites:write, jobs:read.")
		}
		seen[scope] = true
	}
	var secretBytes [32]byte
	rand.Read(secretBytes[:])
	secret := hex.EncodeToString(secretBytes[:])
	id := control.NewID()
	result, err := db.Exec(ctx, `INSERT INTO identity_tokens (id, name, token_hash, scopes)
		SELECT ?, ?, ?, ? FROM identity_owners WHERE id = ?`, id, name, tokenHash(secret), c.Args[1], ownerID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("configure the owner before creating API tokens")
	}
	_, err = fmt.Fprintf(c.Stdout(), "%s %s\n", id, secret)
	return err
}

type revokeToken struct{}

func (revokeToken) Name() string        { return "token:revoke" }
func (revokeToken) Description() string { return "Revoke an API token by ID" }
func (revokeToken) Arguments() []laravel.Argument {
	return []laravel.Argument{{Name: "id", Required: true}}
}

func (revokeToken) Run(ctx context.Context, c *console.Console) error {
	id := c.Args[0]
	if _, err := hex.DecodeString(id); len(id) != 32 || err != nil {
		return console.Usagef("Provide the token ID, not the token secret.")
	}
	result, err := db.Exec(ctx, "DELETE FROM identity_tokens WHERE id = ?", id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("API token not found")
	}
	c.Success("API token revoked.")
	return nil
}
