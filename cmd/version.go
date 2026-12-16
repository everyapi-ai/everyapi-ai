package cmd

import (
	"flag"

	"github.com/everyapi-ai/everyapi-ai/v3/internal/cliout"
	"github.com/everyapi-ai/everyapi-ai/v3/internal/i18n"
	"github.com/everyapi-ai/everyapi-ai/v3/internal/version"
	"github.com/everyapi-ai/everyapi-sdk/config"
)

func Version(args []string) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := rejectFlagPositionals(fs); err != nil {
		return err
	}
	ver, commit := version.Resolve()
	cliout.Printf("everyapi %s (commit %s)\n", ver, commit)
	// A second line rather than a suffix: the installers read the first line for the installed version.
	if config.IsBeta() {
		cliout.Printf(i18n.T("launcher.beta_banner")+"\n", config.BetaAPIBase)
	}
	return nil
}
