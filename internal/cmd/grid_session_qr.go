package cmd

import (
	"os"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/skip2/go-qrcode"
	"golang.org/x/term"
)

func gridSessionQR(ctx *CommandContext, link string) {
	width, tty := ctx.TerminalWidth()
	if !tty || ctx.JSON || os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return
	}

	// Both OpenCode and ordinary phone cameras can scan the HTTPS pairing link.
	qr, err := qrcode.New(link, qrcode.Low)
	if err != nil {
		return
	}
	modules := qr.Bitmap()
	height := 0
	if f, ok := ctx.Stdout.(*os.File); ok {
		_, height, _ = term.GetSize(int(f.Fd()))
	}
	// Leave a column to avoid wrapping and two rows for the shell prompt.
	cols, rows := 2*len(modules)+1, len(modules)+2
	if width < cols || (height > 0 && height < rows) {
		ctx.Logf("To show the mobile QR code, resize your terminal to at least %d columns by %d rows and pair again.\n", cols, rows)
		return
	}

	// Half-block glyphs can leave gaps between rows. Background colors fill the entire cell.
	background := map[bool]string{
		true:  ansi.NewStyle(ansi.AttrBlackBackgroundColor).String(),
		false: ansi.NewStyle(ansi.AttrBrightWhiteBackgroundColor).String(),
	}
	var out strings.Builder
	for _, row := range modules {
		for x, black := range row {
			if x == 0 || black != row[x-1] {
				out.WriteString(background[black])
			}
			out.WriteString("  ")
		}
		out.WriteString(ansi.ResetStyle + "\n")
	}
	ctx.Output(out.String())
}
