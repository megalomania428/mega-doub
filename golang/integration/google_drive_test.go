//go:build integration

package integration

// cspell:ignore doub duplicacy gcd httptest oauth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"golang.org/x/oauth2/jwt"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/option"
)

// TestGoogleDrive runs the scenario in a new folder of the shared drive named
// MEGA_DOUB_IT_GCD_DRIVE, inside its folder mega-doub-it that the user creates by hand,
// and moves the new folder to the trash after the scenario. scripts/tests/integration.sh
// writes the key MEGA_DOUB_IT_GCD_JSON to a file and passes its path in
// MEGA_DOUB_IT_GCD_TOKEN.
func TestGoogleDrive(t *testing.T) {
	skipIfStopped(t)
	driveName := os.Getenv("MEGA_DOUB_IT_GCD_DRIVE")
	token := os.Getenv("MEGA_DOUB_IT_GCD_TOKEN")
	if driveName == "" || token == "" {
		reason := "MEGA_DOUB_IT_GCD_DRIVE or MEGA_DOUB_IT_GCD_JSON is not set," +
			" scripts/tests/integration.sh passes the key of Google Drive from it"
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal(reason)
		}
		t.Skip(reason)
	}
	// The CLIs are checked before the folder is created, so a run without them skips
	// without a change of the drive.
	duplicacyCLIs(t)
	// The trash runs in the cleanup, after the context of the test is canceled.
	ctx := context.WithoutCancel(t.Context())
	key, err := readGCDKey(token)
	must(t, err)
	service, err := drive.NewService(ctx, option.WithTokenSource(key.tokenSource(ctx)))
	must(t, err)
	run, err := startDriveRun(ctx, service, driveName, runFolderName())
	must(t, err)
	// The test has passed skipIfStopped, and nothing between the returned run and the
	// t.Cleanup of runScenario stops it, so every folder with a returned ID is cleaned.
	runScenario(t,
		WithStorageURL(run.url()),
		WithKeys(map[string]string{"gcd_token": token}),
		WithCleanup(func() {
			if err := run.trash(ctx); err != nil {
				t.Error(err)
			}
		}),
		WithInitDone(run.initDone()...))
}

// fakeAnswers are the answers of the fake Drive: the shared drives of Drives.List, the
// files of Files.List, the file of Files.Get and the statuses of failed requests by
// "<method> <path>".
type fakeAnswers struct {
	drives   []*drive.Drive
	files    []*drive.File
	file     *drive.File
	failures map[string]int
}

// fakeRequest is a request to the fake Drive with its decoded JSON body.
type fakeRequest struct {
	method string
	path   string
	query  url.Values
	body   map[string]any
}

// fakeDrive is the Drive API on httptest: it answers with fakeAnswers and records the
// method, the path, the parameters and the body of every request.
type fakeDrive struct {
	answers  fakeAnswers
	mu       sync.Mutex
	requests []fakeRequest
}

// newFakeDrive starts a fake Drive with answers and returns it with a client of it.
func newFakeDrive(t *testing.T, answers fakeAnswers) (*fakeDrive, *drive.Service) {
	t.Helper()
	fake := &fakeDrive{answers: answers}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	service, err := drive.NewService(t.Context(),
		option.WithEndpoint(server.URL+"/drive/v3/"), option.WithHTTPClient(server.Client()))
	must(t, err)
	return fake, service
}

// ServeHTTP records the request and answers it.
func (f *fakeDrive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	request := fakeRequest{method: r.Method, path: r.URL.Path, query: r.URL.Query()}
	// A request without a body leaves body nil.
	_ = json.NewDecoder(r.Body).Decode(&request.body)
	f.mu.Lock()
	f.requests = append(f.requests, request)
	f.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	if status, ok := f.answers.failures[key]; ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"code":` + strconv.Itoa(status) +
			`,"message":"fake failure"}}`))
		return
	}
	id, isFile := strings.CutPrefix(r.URL.Path, "/drive/v3/files/")
	var answer any
	switch {
	case key == "GET /drive/v3/drives":
		answer = &drive.DriveList{Drives: f.answers.drives}
	case key == "GET /drive/v3/files":
		answer = &drive.FileList{Files: f.answers.files}
	case key == "POST /drive/v3/files":
		answer = &drive.File{Id: "run-id"}
	case isFile && r.Method == http.MethodGet:
		answer = f.answers.file
	case isFile && r.Method == http.MethodPatch:
		answer = &drive.File{Id: id, Trashed: true}
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

// taken returns the recorded requests.
func (f *fakeDrive) taken() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// wantRequest is an expected request: the method, the path, the query parameters with
// their values and the body, when it is not nil.
type wantRequest struct {
	method string
	path   string
	params map[string]string
	body   map[string]any
}

// checkRequests compares the requests to the fake Drive with want one by one.
func checkRequests(t *testing.T, got []fakeRequest, want []wantRequest) {
	t.Helper()
	var gotLines, wantLines []string
	for _, r := range got {
		gotLines = append(gotLines, r.method+" "+r.path)
	}
	for _, r := range want {
		wantLines = append(wantLines, r.method+" "+r.path)
	}
	if !reflect.DeepEqual(gotLines, wantLines) {
		t.Errorf("requests = %q, want %q", gotLines, wantLines)
		return
	}
	for i, w := range want {
		for name, value := range w.params {
			if got[i].query.Get(name) != value {
				t.Errorf("%s: %s = %q, want %q", wantLines[i], name, got[i].query.Get(name),
					value)
			}
		}
		if w.body != nil && !reflect.DeepEqual(got[i].body, w.body) {
			t.Errorf("%s: body = %v, want %v", wantLines[i], got[i].body, w.body)
		}
	}
}

// The names and the IDs of the fake Drive.
const (
	fakeDriveName = "it-drive"
	fakeFolder    = "7-1-abcdefgh"
)

// The requests of a successful run in their order.
var (
	wantDriveList = wantRequest{method: http.MethodGet, path: "/drive/v3/drives",
		params: map[string]string{"q": "name = 'it-drive'"}}
	wantTopList = wantRequest{method: http.MethodGet, path: "/drive/v3/files",
		params: map[string]string{
			"q": "name = 'mega-doub-it' and 'drive-id' in parents and" +
				" trashed = false",
			"corpora":                   "drive",
			"driveId":                   "drive-id",
			"includeItemsFromAllDrives": "true",
			"supportsAllDrives":         "true",
		}}
	wantCreate = wantRequest{method: http.MethodPost, path: "/drive/v3/files",
		params: map[string]string{"supportsAllDrives": "true", "fields": "id"},
		body: map[string]any{"name": fakeFolder, "mimeType": folderType,
			"parents": []any{"top-id"}}}
	wantGet = wantRequest{method: http.MethodGet, path: "/drive/v3/files/run-id",
		params: map[string]string{"supportsAllDrives": "true",
			"fields": "id, name, parents, mimeType, trashed"}}
	wantTrash = wantRequest{method: http.MethodPatch, path: "/drive/v3/files/run-id",
		params: map[string]string{"supportsAllDrives": "true"},
		body:   map[string]any{"trashed": true}}
)

// fakeFound are the answers of the searches of a successful run.
func fakeFound() fakeAnswers {
	return fakeAnswers{
		drives: []*drive.Drive{{Id: "drive-id", Name: fakeDriveName}},
		files:  []*drive.File{{Id: "top-id", Name: topFolder, MimeType: folderType}},
	}
}

// fakeRunFile returns the folder of the run as Files.Get answers it, changed by change.
func fakeRunFile(change func(*drive.File)) *drive.File {
	file := &drive.File{Id: "run-id", Name: fakeFolder, MimeType: folderType,
		Parents: []string{"top-id"}}
	if change != nil {
		change(file)
	}
	return file
}

func Test_readGCDKey(t *testing.T) {
	type args struct {
		path string
	}
	tests := []struct {
		name    string
		data    string
		args    args
		want    *gcdKey
		wantErr bool
	}{
		{
			name: "service account with scope and subject",
			data: `{"type": "service_account", "client_email": "fake-it@example.invalid",
				"private_key": "fake-private-key", "private_key_id": "fake-key-id",
				"token_uri": "https://oauth2.example.invalid/token",
				"scope": "https://www.googleapis.com/auth/drive.file",
				"subject": "fake-user@example.invalid"}`,
			want: &gcdKey{account: &jwt.Config{
				Email:        "fake-it@example.invalid",
				PrivateKey:   []byte("fake-private-key"),
				PrivateKeyID: "fake-key-id",
				Scopes:       []string{"https://www.googleapis.com/auth/drive.file"},
				TokenURL:     "https://oauth2.example.invalid/token",
				Subject:      "fake-user@example.invalid",
			}},
		},
		{
			name: "service account with defaults",
			data: `{"type": "service_account", "client_email": "fake-it@example.invalid",
				"private_key": "fake-private-key"}`,
			want: &gcdKey{account: &jwt.Config{
				Email:      "fake-it@example.invalid",
				PrivateKey: []byte("fake-private-key"),
				Scopes:     []string{drive.DriveScope},
				TokenURL:   google.JWTTokenURL,
			}},
		},
		{
			name: "service account with an empty scope",
			data: `{"type": "service_account", "private_key": "fake-private-key",
				"scope": ""}`,
			want: &gcdKey{account: &jwt.Config{
				PrivateKey: []byte("fake-private-key"),
				Scopes:     []string{""},
				TokenURL:   google.JWTTokenURL,
			}},
		},
		{
			name:    "scope that is not a string",
			data:    `{"type": "service_account", "scope": ["fake-scope"]}`,
			wantErr: true,
		},
		{
			name:    "subject that is not a string",
			data:    `{"type": "service_account", "subject": 1}`,
			wantErr: true,
		},
		{
			name: "OAuth token of a user",
			data: `{"client_id": "fake-client-id", "client_secret": "fake-client-secret",
				"end_point": {"TokenURL": "https://oauth2.example.invalid/token"},
				"token": {"access_token": "fake-access-token",
				"refresh_token": "fake-refresh-token", "expiry": "2026-01-02T03:04:05Z"}}`,
			want: &gcdKey{
				user: &oauth2.Config{
					ClientID:     "fake-client-id",
					ClientSecret: "fake-client-secret",
					Endpoint:     oauth2.Endpoint{TokenURL: "https://oauth2.example.invalid/token"},
				},
				token: &oauth2.Token{
					AccessToken:  "fake-access-token",
					RefreshToken: "fake-refresh-token",
					Expiry:       time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
				},
			},
		},
		{
			name: "type that is not a string",
			data: `{"type": 1, "client_id": "fake-client-id"}`,
			want: &gcdKey{user: &oauth2.Config{ClientID: "fake-client-id"},
				token: &oauth2.Token{}},
		},
		{
			name:    "not JSON",
			data:    "fake-not-json",
			wantErr: true,
		},
		{
			name:    "JSON null",
			data:    "null",
			wantErr: true,
		},
		{
			name:    "no file",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.args.path = filepath.Join(t.TempDir(), "key.json")
			if tt.data != "" {
				must(t, os.WriteFile(tt.args.path, []byte(tt.data), 0o600))
			}
			got, err := readGCDKey(tt.args.path)
			if (err != nil) != tt.wantErr {
				t.Errorf("readGCDKey() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if err != nil && strings.Contains(err.Error(), tt.args.path) {
				t.Errorf("readGCDKey() error = %v names the path", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("readGCDKey() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_startDriveRun(t *testing.T) {
	type args struct {
		ctx       context.Context
		service   *drive.Service
		driveName string
		folder    string
	}
	found := fakeFound()
	tests := []struct {
		name         string
		answers      fakeAnswers
		args         args
		want         *driveRun
		wantErr      bool
		wantText     string
		wantRequests []wantRequest
	}{
		{
			name:    "created",
			answers: found,
			args:    args{driveName: fakeDriveName, folder: fakeFolder},
			want: &driveRun{driveName: fakeDriveName, driveID: "drive-id", topID: "top-id",
				folder: fakeFolder, id: "run-id"},
			wantRequests: []wantRequest{wantDriveList, wantTopList, wantCreate},
		},
		{
			name:     "name with a space",
			answers:  found,
			args:     args{driveName: "it drive", folder: fakeFolder},
			wantErr:  true,
			wantText: "characters other than",
		},
		{
			name:     "ID instead of the name",
			answers:  found,
			args:     args{driveName: "drive-id", folder: fakeFolder},
			wantErr:  true,
			wantText: "duplicacy takes no ID",
			wantRequests: []wantRequest{{method: http.MethodGet, path: "/drive/v3/drives",
				params: map[string]string{"q": "name = 'drive-id'"}}},
		},
		{
			name: "two drives with the name",
			answers: fakeAnswers{drives: []*drive.Drive{{Id: "drive-id", Name: fakeDriveName},
				{Id: "drive-id-2", Name: fakeDriveName}}, files: found.files},
			args:         args{driveName: fakeDriveName, folder: fakeFolder},
			wantErr:      true,
			wantText:     "drive-id, drive-id-2",
			wantRequests: []wantRequest{wantDriveList},
		},
		{
			name: "failed search of the drive",
			answers: fakeAnswers{drives: found.drives, files: found.files,
				failures: map[string]int{"GET /drive/v3/drives": http.StatusForbidden}},
			args:         args{driveName: fakeDriveName, folder: fakeFolder},
			wantErr:      true,
			wantText:     "find the shared drive [it-drive]",
			wantRequests: []wantRequest{wantDriveList},
		},
		{
			name:         "no mega-doub-it",
			answers:      fakeAnswers{drives: found.drives},
			args:         args{driveName: fakeDriveName, folder: fakeFolder},
			wantErr:      true,
			wantText:     "create it by hand",
			wantRequests: []wantRequest{wantDriveList, wantTopList},
		},
		{
			name: "two mega-doub-it",
			answers: fakeAnswers{drives: found.drives, files: []*drive.File{
				{Id: "top-id", Name: topFolder, MimeType: folderType},
				{Id: "top-id-2", Name: "Mega-Doub-It", MimeType: folderType}}},
			args:    args{driveName: fakeDriveName, folder: fakeFolder},
			wantErr: true,
			wantText: "ID top-id named [mega-doub-it], ID top-id-2 named" +
				" [Mega-Doub-It]",
			wantRequests: []wantRequest{wantDriveList, wantTopList},
		},
		{
			name: "mega-doub-it is a file",
			answers: fakeAnswers{drives: found.drives, files: []*drive.File{
				{Id: "top-id", Name: topFolder, MimeType: "text/plain"}}},
			args:         args{driveName: fakeDriveName, folder: fakeFolder},
			wantErr:      true,
			wantText:     "is not a folder",
			wantRequests: []wantRequest{wantDriveList, wantTopList},
		},
		{
			name: "failed creation",
			answers: fakeAnswers{drives: found.drives, files: found.files,
				failures: map[string]int{"POST /drive/v3/files": http.StatusForbidden}},
			args:         args{driveName: fakeDriveName, folder: fakeFolder},
			wantErr:      true,
			wantText:     "create the folder mega-doub-it/7-1-abcdefgh",
			wantRequests: []wantRequest{wantDriveList, wantTopList, wantCreate},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake, service := newFakeDrive(t, tt.answers)
			tt.args.ctx, tt.args.service = t.Context(), service
			got, err := startDriveRun(tt.args.ctx, tt.args.service, tt.args.driveName,
				tt.args.folder)
			if (err != nil) != tt.wantErr {
				t.Errorf("startDriveRun() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if err != nil && !strings.Contains(err.Error(), tt.wantText) {
				t.Errorf("startDriveRun() error = %v, want %q in it", err, tt.wantText)
			}
			if got != nil {
				got.service = nil
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("startDriveRun() = %v, want %v", got, tt.want)
			}
			checkRequests(t, fake.taken(), tt.wantRequests)
		})
	}
}

func Test_driveRun_trash(t *testing.T) {
	type args struct {
		ctx context.Context
	}
	// Every case starts a run on the fake Drive first, so its requests are the whole run.
	start := []wantRequest{wantDriveList, wantTopList, wantCreate}
	tests := []struct {
		name         string
		file         *drive.File
		failures     map[string]int
		args         args
		wantErr      bool
		wantText     string
		wantRequests []wantRequest
	}{
		{
			name:         "trashed",
			file:         fakeRunFile(nil),
			wantRequests: append(slices.Clone(start), wantGet, wantTrash),
		},
		{
			name:         "other name",
			file:         fakeRunFile(func(f *drive.File) { f.Name = "7-1-other" }),
			wantErr:      true,
			wantText:     "its name is [7-1-other]",
			wantRequests: append(slices.Clone(start), wantGet),
		},
		{
			name:         "other parent",
			file:         fakeRunFile(func(f *drive.File) { f.Parents = []string{"other-id"} }),
			wantErr:      true,
			wantText:     "its parents are [other-id], not [top-id]",
			wantRequests: append(slices.Clone(start), wantGet),
		},
		{
			name: "two parents",
			file: fakeRunFile(func(f *drive.File) {
				f.Parents = []string{"top-id", "other-id"}
			}),
			wantErr:      true,
			wantText:     "its parents are [top-id, other-id], not [top-id]",
			wantRequests: append(slices.Clone(start), wantGet),
		},
		{
			name:         "not a folder",
			file:         fakeRunFile(func(f *drive.File) { f.MimeType = "text/plain" }),
			wantErr:      true,
			wantText:     "its type is [text/plain]",
			wantRequests: append(slices.Clone(start), wantGet),
		},
		{
			name:         "in the trash",
			file:         fakeRunFile(func(f *drive.File) { f.Trashed = true }),
			wantErr:      true,
			wantText:     "it is in the trash already",
			wantRequests: append(slices.Clone(start), wantGet),
		},
		{
			name:         "failed check",
			file:         fakeRunFile(nil),
			failures:     map[string]int{"GET /drive/v3/files/run-id": http.StatusNotFound},
			wantErr:      true,
			wantText:     "check the folder mega-doub-it/7-1-abcdefgh with ID run-id",
			wantRequests: append(slices.Clone(start), wantGet),
		},
		{
			name:     "failed trash",
			file:     fakeRunFile(nil),
			failures: map[string]int{"PATCH /drive/v3/files/run-id": http.StatusForbidden},
			wantErr:  true,
			wantText: "move the folder mega-doub-it/7-1-abcdefgh with ID run-id to the" +
				" trash",
			wantRequests: append(slices.Clone(start), wantGet, wantTrash),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			answers := fakeFound()
			answers.file, answers.failures = tt.file, tt.failures
			fake, service := newFakeDrive(t, answers)
			tt.args.ctx = t.Context()
			r, err := startDriveRun(tt.args.ctx, service, fakeDriveName, fakeFolder)
			must(t, err)
			err = r.trash(tt.args.ctx)
			if (err != nil) != tt.wantErr {
				t.Errorf("driveRun.trash() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), tt.wantText) {
				t.Errorf("driveRun.trash() error = %v, want %q in it", err, tt.wantText)
			}
			checkRequests(t, fake.taken(), tt.wantRequests)
		})
	}
}
