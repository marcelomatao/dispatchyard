package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"time"
)

// loginFlags adds the login command's flags to fs.
func loginFlags(fs *flag.FlagSet) runFunc {
	issuer := fs.String("issuer", "", "the people's sign-in provider's https issuer `URL`")
	clientID := fs.String("client-id", "",
		"the `id` of the public client to sign in with: the broker's own, since it takes only "+
			"ID tokens issued for it, set at the provider to allow redirects to any loopback port")
	broker := fs.String("broker", "",
		"the broker's https `URL`, kept with the sign-in for the commands that call it")
	fresh := fs.Bool("fresh", false,
		"sign in again now, even when the provider remembers you: answering a blocker of level "+
			"C or D needs a sign-in within the last ten minutes")
	var scopes fileList
	fs.Var(&scopes, "scope", "one more `scope` to ask for, such as groups for Dex; may be repeated")
	timeout := fs.Duration("timeout", 5*time.Minute, "how long to wait for the sign-in")
	return func(ctx context.Context, _ string, stdout, stderr io.Writer) int {
		if err := checkLoginFlags(fs, *issuer, *clientID, *broker); err != nil {
			printf(stderr, "dispatchyard login: %v\n\n", err)
			fs.Usage()
			return 2
		}
		path, err := tokenPath()
		if err != nil {
			printf(stderr, "dispatchyard login: %s\n", cleanLine(err.Error()))
			return 1
		}
		tok, err := signIn(ctx, loginConfig{
			Issuer: *issuer, ClientID: *clientID, Scopes: scopes, Fresh: *fresh, Timeout: *timeout,
			Show: func(authURL string) {
				printf(stderr, "Open this address in a browser to sign in:\n\n  %s\n\nWaiting for the sign-in...\n", authURL)
			},
		})
		if err != nil {
			printf(stderr, "dispatchyard login: %s\n", cleanLine(err.Error()))
			return 1
		}
		tok.Broker = *broker
		if err := saveToken(path, tok); err != nil {
			printf(stderr, "dispatchyard login: %s\n", cleanLine(err.Error()))
			return 1
		}
		printf(stdout, "Signed in as %s until %s.\n", cleanLine(tok.Name), tok.Expiry.Local().Format(time.DateTime))
		return 0
	}
}

// checkLoginFlags returns the first usage error in login's flags.
func checkLoginFlags(fs *flag.FlagSet, issuer, clientID, broker string) error {
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case issuer == "":
		return errors.New("name the sign-in provider with --issuer")
	case clientID == "":
		return errors.New("name the client with --client-id")
	}
	if err := checkHTTPS("--issuer", issuer, false); err != nil {
		return err
	}
	if broker != "" {
		return checkHTTPS("--broker", broker, true)
	}
	return nil
}

// checkHTTPS checks that the flag called name holds an https URL with a
// host, and with no path when bare is set.
func checkHTTPS(name, raw string, bare bool) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", name, err)
	case u.Scheme != "https" || u.Host == "" || u.User != nil:
		return fmt.Errorf("%s %q is not an https URL", name, raw)
	case bare && (u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != ""):
		return fmt.Errorf("%s %q: give the broker's address with no path", name, raw)
	}
	return nil
}
