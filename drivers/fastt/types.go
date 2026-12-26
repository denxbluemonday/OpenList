package fastt

// fileEntry is a single file returned by GET /files and GET /files/{code}.
type fileEntry struct {
	Code      string  `json:"code"`
	Name      string  `json:"name"`
	Size      int64   `json:"size"`
	URL       string  `json:"url"`
	ExpiresAt *string `json:"expiresAt"`
	Mime      string  `json:"mime"`
	FolderID  *int64  `json:"folder_id"`
	Downloads int64   `json:"downloads"`
	CreatedAt string  `json:"created_at"`
}

// folderEntry is a single folder returned by GET /folders. parent_id is null
// for top-level folders.
type folderEntry struct {
	ID       int64  `json:"id"`
	ParentID *int64 `json:"parent_id"`
	Name     string `json:"name"`
}

// filesResp is the paginated response of GET /files.
type filesResp struct {
	Data     []fileEntry `json:"data"`
	Page     int         `json:"page"`
	LastPage int         `json:"last_page"`
	Total    int         `json:"total"`
}

// foldersResp is the response of GET /folders (all folders, flat).
type foldersResp struct {
	Data []folderEntry `json:"data"`
}

// meResp is the response of GET /me. It is only used to validate the key.
type meResp struct {
	Username string `json:"username"`
	Email    string `json:"email"`
}

// deleteResp is the response of DELETE /files/{code}.
type deleteResp struct {
	Deleted bool `json:"deleted"`
}

// uploadInitResp is the response of POST /uploads (tus upload session).
type uploadInitResp struct {
	ID        string `json:"id"`
	Endpoint  string `json:"endpoint"`
	Token     string `json:"token"`
	ChunkSize int64  `json:"chunk_size"`
	Parallel  int    `json:"parallel"`
	Code      string `json:"code"`
}

// uploadStatusResp is the response of GET /uploads/{id}.
type uploadStatusResp struct {
	Status string     `json:"status"`
	File   *fileEntry `json:"file"`
}

// dashboardFile is a file row of the website's file list (numeric id + code).
type dashboardFile struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

// dashboardPage is the Inertia payload of the website's /files page, used to
// look up a file's numeric database id (the website routes use it, not code).
type dashboardPage struct {
	Props struct {
		Files struct {
			Data        []dashboardFile `json:"data"`
			NextPageURL *string         `json:"next_page_url"`
		} `json:"files"`
	} `json:"props"`
}

// webErrors is the JSON error envelope of the website routes.
type webErrors struct {
	Message string              `json:"message"`
	Errors  map[string][]string `json:"errors"`
}

// pagePayload is the Inertia "data-page" JSON embedded in the public file page.
type pagePayload struct {
	Props struct {
		// Countdown is the wait (seconds) that starts when the page is loaded,
		// after which the download route accepts a request.
		Countdown int `json:"countdown"`
		File      struct {
			StreamURL string `json:"streamUrl"`
		} `json:"file"`
	} `json:"props"`
}
