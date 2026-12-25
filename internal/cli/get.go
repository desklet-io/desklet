package cli

import (
	"fmt"
	"io"

	"github.com/desklet-io/desklet/internal/agentapi"
)

const stdoutPath = "-"

type GetCommand struct {
	Output string  `short:"o" long:"output" value-name:"PATH" description:"save a file here: a file path, a folder, or - for stdout"`
	Meta   bool    `long:"meta" description:"print the item without downloading its file"`
	Force  bool    `long:"force" description:"overwrite an existing file"`
	Args   GetArgs `positional-args:"yes"`

	CommonHandler
}

type GetArgs struct {
	Item string `positional-arg-name:"item" required:"yes" description:"item id (itm_…)"`
}

type getView struct {
	Item    agentapi.Item `json:"item"`
	SavedTo *string       `json:"savedTo"`
}

func (cmd *GetCommand) Execute([]string) error {
	api, err := cmd.api()
	if err != nil {
		return err
	}
	it, err := api.GetItem(cmd.Ctx, cmd.Args.Item)
	if err != nil {
		return err
	}
	p := cmd.printer()
	isFile := it.IsFile()
	if isFile && !cmd.Meta {
		return cmd.download(api, it)
	}
	if p.json {
		return p.printJSON(getView{Item: it})
	}
	switch {
	case it.Kind == agentapi.KindNote:
		_, err = fmt.Fprintf(p.out, "%s\n\n%s\n", clean(it.Title), clean(it.Body))
	case it.Kind == agentapi.KindLink && it.URL != nil:
		_, err = fmt.Fprintln(p.out, clean(*it.URL))
	case isFile && it.File != nil:
		_, err = fmt.Fprintf(p.out, "%s\n%s, %d bytes, %s\n", clean(it.Title), it.Kind, it.File.Size, clean(it.File.MIME))
	default:
		_, err = fmt.Fprintf(p.out, "%s\n%s\n", clean(it.Title), clean(it.Kind))
	}
	return err
}

func (cmd *GetCommand) download(api *agentapi.Client, it agentapi.Item) (err error) {
	p := cmd.printer()
	var dest string
	if cmd.Output != stdoutPath {
		if dest, err = destFor(cmd.Output, safeName(it.Title, it.ID)); err != nil {
			return err
		}
		if !cmd.Force {
			if err := refuseExisting(dest); err != nil {
				return err
			}
		}
	}
	var size int64
	if it.File != nil {
		size = it.File.Size
	}
	body, err := api.Download(cmd.Ctx, it.ID, size)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := body.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("close download: %w", cerr)
		}
	}()
	if cmd.Output == stdoutPath {
		if _, err := io.Copy(p.out, body); err != nil {
			return fmt.Errorf("write stdout: %w", err)
		}
		return nil
	}
	if err := saveTo(dest, cmd.Force, body); err != nil {
		return err
	}
	cmd.markSaved(dest)
	if p.json {
		return p.printJSON(getView{Item: it, SavedTo: &dest})
	}
	_, err = fmt.Fprintf(p.out, "saved %s\n", dest)
	return err
}
