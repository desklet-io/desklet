package hoststate

import (
	"path/filepath"
	"slices"
)

const maxSessionFolders = 500

type sessionFolder struct {
	Session string `json:"session"`
	Folder  string `json:"folder"`
}

func (d *Dir) sessionFoldersPath() string {
	return filepath.Join(d.root, "session-folders.json")
}

func (d *Dir) SetSessionFolder(session, folder string) error {
	d.sessionFoldersMu.Lock()
	defer d.sessionFoldersMu.Unlock()

	var recs []sessionFolder
	if err := readJSON(d.sessionFoldersPath(), &recs); err != nil {
		return err
	}

	recs = slices.DeleteFunc(recs, func(r sessionFolder) bool { return r.Session == session })
	recs = append(recs, sessionFolder{Session: session, Folder: folder})
	return writeJSON(d.sessionFoldersPath(), recs[max(len(recs)-maxSessionFolders, 0):])
}

func (d *Dir) SessionFolder(session string) (string, error) {
	d.sessionFoldersMu.Lock()
	defer d.sessionFoldersMu.Unlock()

	var recs []sessionFolder
	if err := readJSON(d.sessionFoldersPath(), &recs); err != nil {
		return "", err
	}
	for _, r := range recs {
		if r.Session == session {
			return r.Folder, nil
		}
	}
	return "", nil
}
