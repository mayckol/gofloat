package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/service"
)

// usage names every command. It is the error of an unknown command.
const usage = "the commands are: api (serve), api healthcheck, api migrate, " +
	"api client create --name <name> --role <role>, api client disable --name <name> --by <person>, " +
	"api key create --client <name> [--env live|test] [--ttl <duration or days, like 30d>], " +
	"api key revoke <key_id> --by <person>"

// accessCommand runs one client or key subcommand on its arguments, the flags included.
type accessCommand func(ctx context.Context, access *service.APIAccess, args []string) error

// accessCommands are the subcommands that manage API access, by their first two words.
var accessCommands = map[string]accessCommand{
	"client create":  clientCreate,
	"client disable": clientDisable,
	"key create":     keyCreate,
	"key revoke":     keyRevoke,
}

// runAccess runs a client or key subcommand. It opens no port: it runs next to the live server.
// A refusal or a database error is one JSON line on stderr and exit code 1.
func runAccess(args []string) {
	command, known := accessCommands[strings.Join(args[:min(2, len(args))], " ")]
	if !known {
		failUnknownCommand(args)
	}
	name := strings.Join(args[:2], " ")
	cfg := loadConfig()
	pool, err := database.NewPool(database.PoolOptions{
		URL:             cfg.DatabaseURL,
		MaxConns:        1,
		ConnectTimeout:  cfg.DBConnectTimeout,
		MaxConnLifetime: cfg.DBMaxConnLifetime,
		MaxConnIdleTime: cfg.DBMaxConnIdleTime,
	})
	if err != nil {
		fail(name, err)
	}
	defer pool.Close()
	ctx, cancel := context.WithTimeout(context.Background(), cfg.DBConnectTimeout)
	defer cancel()
	if err := command(ctx, service.NewAPIAccess(repository.NewAPIAccessRepository(pool)), args[2:]); err != nil {
		fail(name, err)
	}
}

func clientCreate(ctx context.Context, access *service.APIAccess, args []string) error {
	flags := newFlagSet()
	name := flags.String("name", "", "")
	role := flags.String("role", "", "")
	if _, err := parseFlags(flags, args, 0); err != nil {
		return err
	}
	client, err := access.CreateClient(ctx, *name, *role)
	if err != nil {
		return err
	}
	fmt.Printf("created client %s with role %s and id %s\n", client.Name, client.Role, client.ID)
	return nil
}

func clientDisable(ctx context.Context, access *service.APIAccess, args []string) error {
	flags := newFlagSet()
	name := flags.String("name", "", "")
	by := flags.String("by", "", "")
	if _, err := parseFlags(flags, args, 0); err != nil {
		return err
	}
	client, disabledNow, err := access.DisableClient(ctx, *name, *by)
	if err != nil {
		return err
	}
	if !disabledNow {
		fmt.Printf("client %s was already disabled by %s at %s: nothing changed\n", client.Name, client.DisabledBy, client.DisabledAt.Format(time.RFC3339))
		return nil
	}
	fmt.Printf("disabled client %s: its keys stop working at the next reload\n", client.Name)
	return nil
}

// keyCreate prints the key alone on stdout, so a script can capture it, and its key_id and expiry on
// stderr. The key is shown this once and never logged.
func keyCreate(ctx context.Context, access *service.APIAccess, args []string) error {
	flags := newFlagSet()
	client := flags.String("client", "", "")
	env := flags.String("env", "live", "")
	ttl := flags.String("ttl", "", "")
	if _, err := parseFlags(flags, args, 0); err != nil {
		return err
	}
	key, stored, err := access.CreateKey(ctx, service.NewKey{ClientName: *client, Env: *env, TTL: *ttl})
	if err != nil {
		return err
	}
	fmt.Println(key)
	fmt.Fprintf(os.Stderr, "key_id=%s expires_at=%s (the key above is shown once and cannot be shown again)\n",
		stored.KeyID, stored.ExpiresAt.Format(time.RFC3339))
	return nil
}

func keyRevoke(ctx context.Context, access *service.APIAccess, args []string) error {
	flags := newFlagSet()
	by := flags.String("by", "", "")
	positional, err := parseFlags(flags, args, 1)
	if err != nil {
		return err
	}
	key, revokedNow, err := access.RevokeKey(ctx, positional[0], *by)
	if err != nil {
		return err
	}
	if !revokedNow {
		fmt.Printf("key %s was already revoked by %s at %s: nothing changed\n", key.KeyID, key.RevokedBy, key.RevokedAt.Format(time.RFC3339))
		return nil
	}
	fmt.Printf("revoked key %s: it stops working at the next reload\n", key.KeyID)
	return nil
}

// newFlagSet returns a flag set that writes nothing, so a bad flag is reported once, as JSON.
func newFlagSet() *flag.FlagSet {
	flags := flag.NewFlagSet("api", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	return flags
}

// parseFlags parses args with flags allowed before and after the positional arguments, and returns
// those, which must be exactly want many.
func parseFlags(flags *flag.FlagSet, args []string, want int) ([]string, error) {
	var positional []string
	for len(args) > 0 {
		if err := flags.Parse(args); err != nil {
			return nil, fmt.Errorf("%w; %s", err, usage)
		}
		if flags.NArg() == 0 {
			break
		}
		positional = append(positional, flags.Arg(0))
		args = flags.Args()[1:]
	}
	if len(positional) != want {
		return nil, fmt.Errorf("want %d positional arguments, got %d; %s", want, len(positional), usage)
	}
	return positional, nil
}

func failUnknownCommand(args []string) {
	fail("unknown command", fmt.Errorf("arguments %q: %s", args, usage))
}
