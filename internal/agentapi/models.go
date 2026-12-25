package agentapi

import "time"

const (
	KindNote  = "note"
	KindLink  = "link"
	KindImage = "image"
	KindFile  = "file"
)

type Author struct {
	Type string  `json:"type"`
	ID   *string `json:"id"`
	Name string  `json:"name"`
}

type ItemFile struct {
	Size   int64  `json:"size"`
	MIME   string `json:"mime"`
	Width  *int   `json:"width"`
	Height *int   `json:"height"`
	Thumb  bool   `json:"thumb"`
}

type Item struct {
	ID           string     `json:"id"`
	DeskID       string     `json:"deskId"`
	Kind         string     `json:"kind"`
	Title        string     `json:"title"`
	Body         string     `json:"body"`
	URL          *string    `json:"url"`
	File         *ItemFile  `json:"file"`
	Pinned       bool       `json:"pinned"`
	Color        string     `json:"color"`
	Author       Author     `json:"author"`
	EditedBy     *Author    `json:"editedBy"`
	EditedAt     *time.Time `json:"editedAt"`
	VersionOf    *string    `json:"versionOf"`
	Version      int        `json:"version"`
	UploadStatus string     `json:"uploadStatus"`
	DoneAt       *time.Time `json:"doneAt"`
	InReplyTo    *string    `json:"inReplyTo"`
	CreatedAt    time.Time  `json:"createdAt"`
	UpdatedAt    time.Time  `json:"updatedAt"`
}

func (it Item) IsFile() bool {
	return it.Kind == KindImage || it.Kind == KindFile
}

type Desk struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Position  int       `json:"position"`
	Inbox     bool      `json:"inbox"`
	OpenCount *int      `json:"openCount"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type DeskList struct {
	Mode  string `json:"mode"`
	Desks []Desk `json:"desks"`
}

type ItemPage struct {
	Items      []Item  `json:"items"`
	NextCursor *string `json:"nextCursor"`
}

type Status struct {
	State  string    `json:"state"`
	Text   string    `json:"text"`
	ItemID *string   `json:"itemId"`
	TaskID *string   `json:"taskId"`
	At     time.Time `json:"at"`
}

type UploadPut struct {
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt time.Time         `json:"expiresAt"`
}

type UploadPart struct {
	Number int    `json:"number"`
	Size   int64  `json:"size"`
	URL    string `json:"url"`
}

type UploadMultipart struct {
	PartSize  int64        `json:"partSize"`
	ExpiresAt time.Time    `json:"expiresAt"`
	Parts     []UploadPart `json:"parts"`
}

type UploadResponse struct {
	ID        string           `json:"id"`
	Item      Item             `json:"item"`
	ExpiresAt time.Time        `json:"expiresAt"`
	Put       *UploadPut       `json:"put"`
	Multipart *UploadMultipart `json:"multipart"`
}
