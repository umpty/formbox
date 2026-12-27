// Command formbox takes what people send with the forms of static sites.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/umpty/formbox/internal/server"
)

const (
	exitFailure = 1
	exitUsage   = 2
	exitSignal  = 128
)

const exitCodes = `Exit codes: 0 success, 1 failure, 2 wrong usage, 128 plus the number of a signal.
A server that is told to stop finishes what is under way and ends with 0.`

var errCommand = errors.New("unknown command")

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := context.WithCancelCause(context.Background())
	defer stop(nil)

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)

	go func() {
		stop(signalError{<-signals})
		signal.Stop(signals)
	}()

	command := root()

	found, err := command.ExecuteContextC(ctx)
	if err == nil || closedPipe(err) && !errors.Is(err, errPartial) {
		return 0
	}

	if caught, ok := errors.AsType[signalError](context.Cause(ctx)); ok && errors.Is(err, context.Canceled) {
		return caught.code()
	}

	_, _ = fmt.Fprintf(os.Stderr, "formbox: %s\n", strings.ReplaceAll(err.Error(), "\n", "\nformbox: "))

	if _, usage := errors.AsType[usageError](err); usage {
		_, _ = fmt.Fprintf(os.Stderr, "usage: %s\n", found.UseLine())

		return exitUsage
	}

	return exitFailure
}

type signalError struct{ os.Signal }

func (s signalError) Error() string { return s.String() }

func (s signalError) code() int {
	if number, ok := s.Signal.(syscall.Signal); ok {
		return exitSignal + int(number)
	}

	return exitFailure
}

type usageError struct{ error }

func (u usageError) Unwrap() error { return u.error }

func root() *cobra.Command {
	command := &cobra.Command{
		Use:           "formbox",
		Short:         "Takes the forms of static sites, stores every entry and sends it on by mail or webhook",
		Example:       "  formbox serve\n  formbox serve --listen :8080 --url https://forms.example.com",
		Version:       version(),
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          known,
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
	}
	command.SuggestionsMinimumDistance = 2
	command.SetVersionTemplate("formbox {{.Version}}\n")
	command.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })
	command.SetOut(os.Stdout)
	command.SetErr(os.Stderr)
	command.SetUsageTemplate(command.UsageTemplate() + "\n" + exitCodes + "\n")
	command.AddCommand(serveCommand(), passwordCommand(), backupCommand(), healthCommand())

	return command
}

// known refuses an unknown command and names the ones that look like it.
func known(command *cobra.Command, arguments []string) error {
	if len(arguments) == 0 {
		return nil
	}

	if near := command.SuggestionsFor(arguments[0]); len(near) > 0 {
		return usageError{fmt.Errorf("%w %q, did you mean %s", errCommand, arguments[0], strings.Join(near, " or "))}
	}

	return usageError{fmt.Errorf("%w %q", errCommand, arguments[0])}
}

// usage marks a wrong number of arguments as wrong usage.
func usage(check cobra.PositionalArgs) cobra.PositionalArgs {
	return func(command *cobra.Command, arguments []string) error {
		if err := check(command, arguments); err != nil {
			return usageError{err}
		}

		return nil
	}
}

func serveCommand() *cobra.Command {
	command := &cobra.Command{
		Use:     "serve",
		Short:   "Run the server",
		Example: "  formbox serve\n  FORMBOX_URL=https://forms.example.com formbox serve --listen :8080",
		Args:    usage(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			settings, err := server.Parse(settingsOf(command, server.SettingList()))
			if err != nil {
				return usageError{err}
			}

			log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
			warnUnknown(log)

			return server.Run(command.Context(), settings, version(), log, os.Stderr)
		},
	}

	settings := server.SettingList()
	addSettings(command, settings, "\nThe password for the mail server is only read from the environment:\n\n  "+
		server.PasswordVariable+"\n  "+server.PasswordFileVariable+"  the name of a file that holds it\n")

	return command
}

// addSettings makes an option of every setting and lists its variable in the help, and more after them.
func addSettings(command *cobra.Command, settings []server.Setting, more string) {
	var variables strings.Builder

	for _, setting := range settings {
		command.Flags().String(setting.Option, setting.Default, setting.Help)

		_, _ = fmt.Fprintf(&variables, "  %-24s --%s\n", setting.Variable, setting.Option)
	}

	command.Flags().SortFlags = false
	command.Long = command.Short + ".\n\nEvery option can also be set in the environment. An option wins.\n\n" + variables.String() + more
}

// settingsOf reads a setting from the options, then from the environment, then takes the default.
func settingsOf(command *cobra.Command, settings []server.Setting) func(option string) string {
	return func(option string) string {
		flag := command.Flags().Lookup(option)
		if flag.Changed {
			return flag.Value.String()
		}

		for _, setting := range settings {
			if setting.Option == option {
				if text := os.Getenv(setting.Variable); text != "" {
					return text
				}
			}
		}

		return flag.DefValue
	}
}

// warnUnknown finds misspelled variables, which would otherwise do nothing without a word.
func warnUnknown(log *slog.Logger) {
	known := map[string]bool{server.PasswordVariable: true, server.PasswordFileVariable: true}
	for _, setting := range server.SettingList() {
		known[setting.Variable] = true
	}

	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "FORMBOX_") && !known[name] {
			log.Warn("an unknown setting is ignored", "variable", name)
		}
	}
}

// version returns the tag the program was built from.
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}

	return info.Main.Version
}

// closedPipe reports whether err says that the reader of the output is gone.
// On Unix the runtime ends the program with SIGPIPE before a write returns.
func closedPipe(err error) bool {
	const brokenPipe, noData = syscall.Errno(109), syscall.Errno(232)

	return runtime.GOOS == "windows" && (errors.Is(err, brokenPipe) || errors.Is(err, noData))
}
