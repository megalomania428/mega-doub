//go:build integration

// Package integration is documented in manifest.go.
package integration

// cspell:ignore doub duplicacy gcd oauth

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	duplicacy "duplicacy.invalid/v3/src"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"golang.org/x/oauth2/jwt"
	"google.golang.org/api/drive/v3"
)

// topFolder is the folder in the root of the shared drive that holds the folders of the
// runs. The user creates it by hand, and the test never creates or changes it.
const topFolder = "mega-doub-it"

// folderType is the MIME type of a folder of Google Drive.
const folderType = "application/vnd.google-apps.folder"

// fileFields are the fields of the folder of a run that the test checks before the
// trash; without them Drive answers only a part of them, and the check would pass on
// zero values.
const fileFields = "id, name, parents, mimeType, trashed"

// driveTimeout limits the requests of one step of the test to Drive.
const driveTimeout = 2 * time.Minute

// driveNamePattern matches the names of shared drives that storage.url can hold: before
// @ the regular expression of the URL in duplicacy and mega-doub takes only them.
var driveNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.!-]+$`)

// gcdKey is the key file of gcd_token, read as duplicacy reads it: a key of a service
// account with the optional fields scope and subject, or any other object as the OAuth
// token of a user in the form of duplicacy.GCDConfig.
type gcdKey struct {
	account *jwt.Config
	user    *oauth2.Config
	token   *oauth2.Token
}

// readGCDKey reads the key file path. The errors name neither the path nor the content.
func readGCDKey(path string) (*gcdKey, error) {
	description, err := os.ReadFile(path)
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return nil, fmt.Errorf("read the key file of gcd_token: %w", err)
	}
	var object map[string]any
	if json.Unmarshal(description, &object) != nil || object == nil {
		return nil, errors.New("the key file of gcd_token is not a JSON object")
	}
	if kind, ok := object["type"].(string); ok && kind == "service_account" {
		return serviceAccountKey(description, object)
	}
	var config duplicacy.GCDConfig
	if json.Unmarshal(description, &config) != nil {
		return nil, errors.New("the key file of gcd_token is not an OAuth token of duplicacy")
	}
	return &gcdKey{
		user: &oauth2.Config{
			ClientID:     config.ClientID,
			ClientSecret: config.ClientSecret,
			Endpoint:     config.Endpoint,
		},
		token: &config.Token,
	}, nil
}

// serviceAccountKey reads the key of a service account. A present scope replaces the
// default scope of duplicacy even when it is empty, as in duplicacy; a scope or a subject
// that is not a string is an error, where duplicacy panics.
func serviceAccountKey(description []byte, object map[string]any) (*gcdKey, error) {
	scope := drive.DriveScope
	if value, ok := object["scope"]; ok {
		text, isText := value.(string)
		if !isText {
			return nil, errors.New("scope of the key file of gcd_token is not a string")
		}
		scope = text
	}
	config, err := google.JWTConfigFromJSON(description, scope)
	if err != nil {
		return nil, errors.New("the key file of gcd_token is not a key of a service account")
	}
	if value, ok := object["subject"]; ok {
		text, isText := value.(string)
		if !isText {
			return nil, errors.New("subject of the key file of gcd_token is not a string")
		}
		config.Subject = text
	}
	return &gcdKey{account: config}, nil
}

// tokenSource returns the tokens of the key. The OAuth token refreshes its access token
// with the refresh token in memory; the key file stays as it is.
func (k *gcdKey) tokenSource(ctx context.Context) oauth2.TokenSource {
	// The token requests do not get the deadlines of the Drive requests, so their own
	// client limits them.
	ctx = context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Timeout: driveTimeout})
	if k.account != nil {
		return k.account.TokenSource(ctx)
	}
	return k.user.TokenSource(ctx, k.token)
}

// runFolderName returns the name of the folder of a run:
// <GITHUB_RUN_NUMBER>-<GITHUB_RUN_ATTEMPT>-<random suffix>, with a number 0 outside
// GitHub Actions and when GitHub Actions leaves it empty, like scripts/build.sh.
func runFolderName() string {
	number, attempt := "0", "0"
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		number = cmp.Or(os.Getenv("GITHUB_RUN_NUMBER"), number)
		attempt = cmp.Or(os.Getenv("GITHUB_RUN_ATTEMPT"), attempt)
	}
	return number + "-" + attempt + "-" + strings.ToLower(rand.Text()[:8])
}

// driveRun is the folder of one run of the test in the folder mega-doub-it of a shared
// drive. The test creates it, and the trash is the only other change of the drive.
type driveRun struct {
	service   *drive.Service
	driveName string
	driveID   string
	topID     string
	folder    string
	id        string
}

// startDriveRun finds the shared drive driveName and its folder mega-doub-it and creates
// the folder folder in it; the creation is the only request that changes the drive.
func startDriveRun(
	ctx context.Context, service *drive.Service, driveName, folder string,
) (*driveRun, error) {
	ctx, cancel := context.WithTimeout(ctx, driveTimeout)
	defer cancel()
	r := &driveRun{service: service, driveName: driveName, folder: folder}
	if err := r.findDrive(ctx); err != nil {
		return nil, err
	}
	if err := r.findTop(ctx); err != nil {
		return nil, err
	}
	if err := r.create(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

// findDrive finds the ID of the only shared drive with the name driveName. duplicacy
// finds the drive of storage.url only by its name, so an ID does not do.
func (r *driveRun) findDrive(ctx context.Context) error {
	if !driveNamePattern.MatchString(r.driveName) {
		return fmt.Errorf("the name [%s] of the shared drive has characters other than"+
			" A-Z, a-z, 0-9, _, ., ! and -, which storage.url cannot hold", r.driveName)
	}
	var ids []string
	err := r.service.Drives.List().Q("name = '"+r.driveName+"'").PageSize(100).
		Fields("nextPageToken, drives(id, name)").
		Pages(ctx, func(list *drive.DriveList) error {
			for _, d := range list.Drives {
				if d.Name == r.driveName {
					ids = append(ids, d.Id)
				}
			}
			return nil
		})
	switch {
	case err != nil:
		return fmt.Errorf("find the shared drive [%s]: %w", r.driveName, err)
	case len(ids) == 0:
		return fmt.Errorf("no shared drive of the account is named [%s];"+
			" MEGA_DOUB_IT_GCD_DRIVE is the name of the drive, duplicacy takes no ID",
			r.driveName)
	case len(ids) > 1:
		return fmt.Errorf("%d shared drives are named [%s]: %s; duplicacy would take one"+
			" of them", len(ids), r.driveName, strings.Join(ids, ", "))
	}
	r.driveID = ids[0]
	return nil
}

// findTop finds the folder mega-doub-it in the root of the drive. Drive compares the
// name without regard to the case, and duplicacy takes the first object of the answer,
// so any other object of the answer, whatever its name or type, is an error too.
func (r *driveRun) findTop(ctx context.Context) error {
	var found []*drive.File
	query := "name = '" + topFolder + "' and '" + r.driveID + "' in parents and" +
		" trashed = false"
	err := r.service.Files.List().Q(query).Corpora("drive").DriveId(r.driveID).
		IncludeItemsFromAllDrives(true).SupportsAllDrives(true).PageSize(100).
		Fields("nextPageToken, files(id, name, mimeType)").
		Pages(ctx, func(list *drive.FileList) error {
			found = append(found, list.Files...)
			return nil
		})
	if err != nil {
		return fmt.Errorf("find the folder %s of the shared drive [%s]: %w", topFolder,
			r.driveName, err)
	}
	switch {
	case len(found) == 0:
		return fmt.Errorf("no folder %s in the root of the shared drive [%s]: create it"+
			" by hand", topFolder, r.driveName)
	case len(found) > 1:
		objects := make([]string, 0, len(found))
		for _, f := range found {
			objects = append(objects, "ID "+f.Id+" named ["+f.Name+"]")
		}
		return fmt.Errorf("%d objects are named %s in the root of the shared drive [%s]:"+
			" %s; duplicacy would take one of them", len(found), topFolder, r.driveName,
			strings.Join(objects, ", "))
	case found[0].Name != topFolder:
		return fmt.Errorf("the only object named like %s in the root of the shared drive"+
			" [%s], ID %s, is named [%s]", topFolder, r.driveName, found[0].Id,
			found[0].Name)
	case found[0].MimeType != folderType:
		return fmt.Errorf("%s in the root of the shared drive [%s] with ID %s is not a"+
			" folder", topFolder, r.driveName, found[0].Id)
	}
	r.topID = found[0].Id
	return nil
}

// create creates the folder of the run in mega-doub-it and keeps its ID.
func (r *driveRun) create(ctx context.Context) error {
	file := &drive.File{Name: r.folder, MimeType: folderType, Parents: []string{r.topID}}
	created, err := r.service.Files.Create(file).SupportsAllDrives(true).Fields("id").
		Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("create the folder %s/%s of the shared drive [%s]: %w",
			topFolder, r.folder, r.driveName, err)
	}
	if created.Id == "" {
		return fmt.Errorf("create the folder %s/%s of the shared drive [%s]: no ID",
			topFolder, r.folder, r.driveName)
	}
	r.id = created.Id
	return nil
}

// url returns storage.url of the folder of the run.
func (r *driveRun) url() string {
	return "gcd://" + r.driveName + "@" + topFolder + "/" + r.folder
}

// initDone returns the lines about the drive for the pause after init.
func (r *driveRun) initDone() []string {
	return []string{
		"shared drive " + r.driveName + ": ID " + r.driveID,
		topFolder + ": ID " + r.topID,
		"folder " + topFolder + "/" + r.folder + ": ID " + r.id + ", created by the test",
	}
}

// trash moves the folder of the run to the trash by its ID, but only when it is still the
// folder that the run created: the same name, the only parent mega-doub-it, a folder and
// not in the trash. Otherwise the drive stays unchanged.
func (r *driveRun) trash(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, driveTimeout)
	defer cancel()
	path := topFolder + "/" + r.folder
	file, err := r.service.Files.Get(r.id).SupportsAllDrives(true).Fields(fileFields).
		Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("check the folder %s with ID %s before the trash: %w", path, r.id,
			err)
	}
	var problems []string
	if file.Name != r.folder {
		problems = append(problems, "its name is ["+file.Name+"]")
	}
	if len(file.Parents) != 1 || file.Parents[0] != r.topID {
		problems = append(problems, "its parents are ["+strings.Join(file.Parents, ", ")+
			"], not ["+r.topID+"]")
	}
	if file.MimeType != folderType {
		problems = append(problems, "its type is ["+file.MimeType+"]")
	}
	if file.Trashed {
		problems = append(problems, "it is in the trash already")
	}
	if len(problems) > 0 {
		return fmt.Errorf("the folder %s with ID %s is not moved to the trash: %s", path,
			r.id, strings.Join(problems, ", "))
	}
	_, err = r.service.Files.Update(r.id, &drive.File{Trashed: true}).
		SupportsAllDrives(true).Fields("id, trashed").Context(ctx).Do()
	if err != nil {
		return fmt.Errorf("move the folder %s with ID %s to the trash: %w", path, r.id, err)
	}
	return nil
}
