// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"imvault/internal/maintenance"
)

func rehearseRestore(args []string, out io.Writer) error {
	flags := commandFlags("rehearse-restore", out)
	input := flags.String("input", "", "backup directory (required)")
	scratch := flags.String("scratch-dir", "", "parent for the disposable restore directory (defaults to the system temp directory)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *input == "" {
		return errors.New("usage: imvault rehearse-restore --input BACKUP [--scratch-dir DIRECTORY]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := maintenance.RehearseRestore(ctx, *input, *scratch, io.Discard); err != nil {
		return err
	}
	_, err := fmt.Fprintln(out, "Imvault restore, migrations and media inventory checks passed.")
	return err
}
