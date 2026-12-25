package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/argus-env/argus/internal/api"
	"github.com/argus-env/argus/internal/config"
	"github.com/argus-env/argus/internal/dotenv"
	"github.com/argus-env/argus/internal/project"
)

type authenticationClient struct {
	api.Client
	user              api.User
	whoamiErr         error
	authenticateCalls int
	logoutCalls       int
}

type projectListClient struct {
	api.Client
	projects []api.Project
}

type comparisonClient struct {
	api.Client
	remote map[string]string
}

type deletionClient struct {
	api.Client
	err    error
	called bool
}

type pullClient struct {
	api.Client
	environments map[string]map[string]string
	projects     []api.Project
}

type sharingClient struct {
	api.Client
	projects  []api.Project
	shared    api.Invitation
	usernames []string
	role      string
}

type historyClient struct {
	api.Client
	projects  []api.Project
	projectID string
}

type initClient struct {
	api.Client
	projects          []api.Project
	environmentExists bool
	initCalls         int
	pushProject       string
	pushEnvironment   string
	pushVariables     map[string]string
	pushRevision      string
	preview           api.PushPreview
}

func (client *initClient) List(context.Context) ([]api.Project, error) {
	return client.projects, nil
}

func (client *initClient) EnvironmentExists(context.Context, string, string) (bool, error) {
	return client.environmentExists, nil
}

func (client *initClient) PreviewPush(context.Context, string, string, map[string]string) (api.PushPreview, error) {
	return client.preview, nil
}

func (client *initClient) Push(_ context.Context, projectID, environment string, variables map[string]string, revision string) (api.Environment, error) {
	client.pushProject = projectID
	client.pushEnvironment = environment
	client.pushVariables = variables
	client.pushRevision = revision
	return api.Environment{ProjectID: projectID, Name: environment}, nil
}

func (client *initClient) InitProject(context.Context, api.InitProjectRequest) (api.Project, api.Environment, error) {
	client.initCalls++
	return api.Project{}, api.Environment{}, nil
}

func (client *historyClient) List(context.Context) ([]api.Project, error) {
	return client.projects, nil
}
func (client *historyClient) History(_ context.Context, projectID string) ([]api.Activity, error) {
	client.projectID = projectID
	return nil, nil
}

func (client *sharingClient) List(context.Context) ([]api.Project, error) {
	return client.projects, nil
}
func (client *sharingClient) ShareProject(_ context.Context, _ string, username, role string) (api.Invitation, error) {
	client.usernames, client.role = []string{username}, role
	return client.shared, nil
}

func (client *sharingClient) ShareProjects(_ context.Context, _ string, usernames []string, role string) ([]api.Invitation, error) {
	client.usernames, client.role = usernames, role
	invitations := make([]api.Invitation, len(usernames))
	for index := range invitations {
		invitations[index] = client.shared
	}
	return invitations, nil
}

func (client *pullClient) Get(_ context.Context, _, environment string) (map[string]string, error) {
	return client.environments[environment], nil
}

func (client *pullClient) Inspect(_ context.Context, _, environment string) (map[string]string, error) {
	return client.environments[environment], nil
}

func (client *pullClient) List(context.Context) ([]api.Project, error) { return client.projects, nil }

func (client *deletionClient) DeleteVariable(context.Context, string, string, string) error {
	client.called = true
	return client.err
}

func (client *comparisonClient) Inspect(context.Context, string, string) (map[string]string, error) {
	return client.remote, nil
}

func (client *projectListClient) List(context.Context) ([]api.Project, error) {
	return client.projects, nil
}

func (client *authenticationClient) WhoAmI(context.Context) (api.User, error) {
	return client.user, client.whoamiErr
}

func (client *authenticationClient) Authenticate(context.Context) error {
	client.authenticateCalls++
	return nil
}

func (client *authenticationClient) Logout(context.Context) error {
	client.logoutCalls++
	return nil
}

func TestPullRejectsTooManyEnvironments(t *testing.T) {
	app := &application{}
	root := app.rootCommand()
	command, _, err := root.Find([]string{"pull"})
	if err != nil {
		t.Fatal(err)
	}
	err = command.Args(command, []string{"dev", "prod"})
	if err == nil {
		t.Fatal("expected extra environment to fail")
	}
	if !strings.Contains(err.Error(), "too many arguments") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPullAutomaticallyUsesOnlyEnvironment(t *testing.T) {
	t.Setenv("ARGUS_DATA_HOME", t.TempDir())
	directory := t.TempDir()
	if err := config.Save(directory, config.Project{ProjectID: "project-id", ProjectName: "demo"}); err != nil {
		t.Fatal(err)
	}
	client := &pullClient{
		environments: map[string]map[string]string{"prod": {"MODE": "production"}},
		projects:     []api.Project{{ID: "project-id", Name: "demo", Environments: []api.Environment{{Name: "prod"}}}},
	}
	var output bytes.Buffer
	app := &application{client: client, out: &output, cwd: func() (string, error) { return directory, nil }, now: time.Now}
	command := app.pullCommand()
	if err := command.RunE(command, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Pulled prod from demo") {
		t.Fatalf("output = %q", output.String())
	}
	values, err := dotenv.Read(directory)
	if err != nil || values["MODE"] != "production" {
		t.Fatalf("values=%#v err=%v", values, err)
	}
}

func TestCompareVariablesDoesNotExposeValues(t *testing.T) {
	difference := compareVariables(
		map[string]string{"LOCAL": "local-secret", "CHANGED": "old-secret", "SAME": "same"},
		map[string]string{"REMOTE": "remote-secret", "CHANGED": "new-secret", "SAME": "same"},
	)
	if strings.Join(difference.LocalOnly, ",") != "LOCAL" || strings.Join(difference.Changed, ",") != "CHANGED" || strings.Join(difference.RemoteOnly, ",") != "REMOTE" {
		t.Fatalf("difference = %#v", difference)
	}
}

func TestDiffPrintsNamesWithoutValues(t *testing.T) {
	t.Setenv("ARGUS_DATA_HOME", t.TempDir())
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, ".env"), []byte("CHANGED=local-secret\nLOCAL=only-here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(directory, config.Project{ProjectID: "project-id", ProjectName: "demo", Environment: "dev"}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	app := &application{client: &comparisonClient{remote: map[string]string{"CHANGED": "remote-secret", "REMOTE": "only-there"}}, out: &output, cwd: func() (string, error) { return directory, nil }}
	command := app.diffCommand()
	if err := command.RunE(command, []string{"dev"}); err != nil {
		t.Fatal(err)
	}
	got := output.String()
	for _, name := range []string{"CHANGED", "LOCAL", "REMOTE"} {
		if !strings.Contains(got, name) {
			t.Fatalf("output does not contain %q: %s", name, got)
		}
	}
	for _, secret := range []string{"local-secret", "remote-secret", "only-here", "only-there"} {
		if strings.Contains(got, secret) {
			t.Fatalf("output leaked %q: %s", secret, got)
		}
	}
}

func TestProjectLinkSavesGlobalAssociation(t *testing.T) {
	t.Setenv("ARGUS_DATA_HOME", t.TempDir())
	directory := t.TempDir()
	client := &projectListClient{projects: []api.Project{{ID: "project-id", Name: "portfolio", Environments: []api.Environment{{Name: "prod"}}}}}
	app := &application{client: client, out: &bytes.Buffer{}, cwd: func() (string, error) { return directory, nil }, discoverProject: func(string) (project.Discovery, error) { return project.Discovery{}, errors.New("not a repository") }}
	command := app.projectLinkCommand()
	if err := command.RunE(command, []string{"Portfolio"}); err != nil {
		t.Fatal(err)
	}
	linked, err := config.Load(directory)
	if err != nil {
		t.Fatal(err)
	}
	if linked.ProjectID != "project-id" || linked.Environment != "prod" {
		t.Fatalf("linked = %#v", linked)
	}
	if _, err := os.Stat(filepath.Join(directory, ".argus.toml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected project-local config: %v", err)
	}
}

func TestProjectShareWithExplicitRole(t *testing.T) {
	client := &sharingClient{
		projects: []api.Project{{ID: "project-id", Name: "portfolio"}},
		shared:   api.Invitation{Role: "viewer", ExpiresAt: time.Date(2026, 8, 11, 0, 0, 0, 0, time.Local)},
	}
	var output bytes.Buffer
	app := &application{client: client, out: &output}
	command := app.projectShareCommand()
	if err := command.Flags().Set("role", "viewer"); err != nil {
		t.Fatal(err)
	}
	if err := command.RunE(command, []string{"portfolio", "@octocat"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(client.usernames, ",") != "octocat" || client.role != "viewer" {
		t.Fatalf("usernames=%q role=%q", client.usernames, client.role)
	}
	if !strings.Contains(output.String(), "Invited @octocat to portfolio as viewer") {
		t.Fatalf("output = %q", output.String())
	}
}

func TestProjectShareInvitesMultipleUsers(t *testing.T) {
	client := &sharingClient{
		projects: []api.Project{{ID: "project-id", Name: "portfolio"}},
		shared:   api.Invitation{Role: "member", ExpiresAt: time.Date(2026, 8, 11, 0, 0, 0, 0, time.Local)},
	}
	var output bytes.Buffer
	app := &application{client: client, out: &output}
	command := app.shareCommand()
	if err := command.Flags().Set("role", "member"); err != nil {
		t.Fatal(err)
	}
	if err := command.RunE(command, []string{"portfolio", "user1", "@user2", "user3"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(client.usernames, ",") != "user1,user2,user3" {
		t.Fatalf("usernames = %v", client.usernames)
	}
	for _, username := range client.usernames {
		if !strings.Contains(output.String(), "@"+username) {
			t.Fatalf("output missing @%s: %s", username, output.String())
		}
	}
}

func TestShareErrorShowsAvailableRoles(t *testing.T) {
	command := (&application{}).shareCommand()
	err := command.Args(command, nil)
	if err == nil {
		t.Fatal("expected missing arguments to fail")
	}
	for _, role := range []string{"viewer", "member", "admin"} {
		if !strings.Contains(err.Error(), role) {
			t.Fatalf("error does not mention %s: %v", role, err)
		}
	}
}

func TestDeleteUpdatesRemoteBeforeLocalFile(t *testing.T) {
	for _, test := range []struct {
		name       string
		remoteErr  error
		shouldKeep bool
	}{
		{name: "success", shouldKeep: false},
		{name: "remote failure", remoteErr: errors.New("offline"), shouldKeep: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("ARGUS_DATA_HOME", t.TempDir())
			directory := t.TempDir()
			if err := os.WriteFile(filepath.Join(directory, ".env"), []byte("DELETE_ME=secret\nKEEP=yes\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := config.Save(directory, config.Project{ProjectID: "project-id", ProjectName: "demo", Environment: "prod"}); err != nil {
				t.Fatal(err)
			}
			client := &deletionClient{err: test.remoteErr}
			app := &application{
				client: client,
				out:    &bytes.Buffer{},
				cwd:    func() (string, error) { return directory, nil },
				confirmPrompt: func(string) (bool, error) {
					return true, nil
				},
			}
			command := app.deleteCommand()
			err := command.RunE(command, []string{"DELETE_ME"})
			if !client.called {
				t.Fatal("remote delete was not called")
			}
			if test.remoteErr != nil && !errors.Is(err, test.remoteErr) {
				t.Fatalf("error = %v", err)
			}
			values, readErr := dotenv.Read(directory)
			if readErr != nil {
				t.Fatal(readErr)
			}
			_, kept := values["DELETE_ME"]
			if kept != test.shouldKeep || values["KEEP"] != "yes" {
				t.Fatalf("values = %#v", values)
			}
		})
	}
}

func TestSetMissingVariableError(t *testing.T) {
	app := &application{}
	root := app.rootCommand()
	command, _, err := root.Find([]string{"set"})
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Args(command, nil); err == nil || !strings.Contains(err.Error(), "missing variable name") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDestroyRequiresProjectName(t *testing.T) {
	app := &application{}
	command := app.destroyCommand()
	if err := command.Args(command, nil); err == nil || !strings.Contains(err.Error(), "missing project name") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDestroyTargetDoesNotUseCurrentDirectory(t *testing.T) {
	client := &projectListClient{projects: []api.Project{{ID: "project-id", Name: "portfolio"}}}
	app := &application{
		client: client,
		cwd: func() (string, error) {
			t.Fatal("destroy should not inspect the current directory")
			return "", nil
		},
	}

	metadata, err := app.destroyTarget(context.Background(), "Portfolio")
	if err != nil {
		t.Fatal(err)
	}
	if metadata.ProjectID != "project-id" || metadata.ProjectName != "portfolio" {
		t.Fatalf("metadata = %#v", metadata)
	}
}

func TestListShowsEmptyState(t *testing.T) {
	var output bytes.Buffer
	app := &application{
		client: &projectListClient{},
		out:    &output,
		cwd: func() (string, error) {
			t.Fatal("list should not inspect the current directory")
			return "", nil
		},
	}
	command := app.listCommand()

	if err := command.RunE(command, nil); err != nil {
		t.Fatal(err)
	}

	want := "You don't have any projects yet.\n"
	if output.String() != want {
		t.Fatalf("output = %q, want %q", output.String(), want)
	}
}

func TestPrintErrorUsesReadablePrefix(t *testing.T) {
	var output bytes.Buffer
	app := &application{errOut: &output}
	app.printError(errors.New("something went wrong"))
	if got := output.String(); !strings.Contains(got, "Error: something went wrong") {
		t.Fatalf("unexpected output: %q", got)
	}
}

func TestPushCommandReplacesSync(t *testing.T) {
	root := (&application{}).rootCommand()
	foundPush := false
	for _, command := range root.Commands() {
		switch command.Name() {
		case "push":
			foundPush = true
		case "sync":
			t.Fatal("sync command should no longer be registered")
		}
	}
	if !foundPush {
		t.Fatal("push command is not registered")
	}
}

func TestPushPreviewsNamesAndRequiresRemovalConfirmation(t *testing.T) {
	t.Setenv("ARGUS_DATA_HOME", t.TempDir())
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, ".env"), []byte("ADDED=local-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(directory, config.Project{ProjectID: "project-id", ProjectName: "test", Environment: "prod"}); err != nil {
		t.Fatal(err)
	}
	client := &initClient{preview: api.PushPreview{
		Revision: "env:2", Added: []string{"ADDED"}, Changed: []string{"CHANGED"}, Removed: []string{"REMOVED"},
	}}
	var output bytes.Buffer
	var prompts int
	accept := false
	app := &application{
		client: client,
		out:    &output,
		cwd:    func() (string, error) { return directory, nil },
		confirmPrompt: func(message string) (bool, error) {
			prompts++
			if !strings.Contains(message, "Remove 1 remote variables") {
				t.Fatalf("unexpected confirmation: %q", message)
			}
			return accept, nil
		},
	}
	run := func() {
		t.Helper()
		command := app.pushCommand()
		if err := command.RunE(command, nil); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if client.pushRevision != "" || prompts != 1 {
		t.Fatal("declining the confirmation did not cancel the push")
	}
	for _, name := range []string{"ADDED", "CHANGED", "REMOVED"} {
		if !strings.Contains(output.String(), name) {
			t.Fatalf("preview did not include %s", name)
		}
	}
	if strings.Contains(output.String(), "local-secret") {
		t.Fatal("preview printed a variable value")
	}
	accept = true
	run()
	if client.pushRevision != client.preview.Revision || prompts != 2 {
		t.Fatal("confirmed push did not pass the exact preview revision")
	}
}

func TestInitAddsEnvironmentToInitializedProject(t *testing.T) {
	t.Setenv("ARGUS_DATA_HOME", t.TempDir())
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, ".env"), []byte("MODE=development\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(directory, config.Project{ProjectID: "project-id", ProjectName: "xenon", Environment: "prod"}); err != nil {
		t.Fatal(err)
	}
	client := &initClient{}
	var output bytes.Buffer
	app := &application{
		client: client,
		out:    &output,
		cwd:    func() (string, error) { return directory, nil },
		discoverProject: func(string) (project.Discovery, error) {
			return project.Discovery{Root: directory, Repository: "owner/xenon", Name: "xenon"}, nil
		},
	}
	command := app.initCommand()
	if err := command.RunE(command, []string{"dev"}); err != nil {
		t.Fatal(err)
	}
	if client.initCalls != 0 || client.pushProject != "project-id" || client.pushEnvironment != "dev" || client.pushVariables["MODE"] != "development" {
		t.Fatalf("client = %#v", client)
	}
	metadata, err := config.Load(directory)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Environment != "dev" {
		t.Fatalf("metadata = %#v", metadata)
	}
	if !strings.Contains(output.String(), "Initialized environment dev for xenon") {
		t.Fatalf("output = %q", output.String())
	}
}

func TestInitDoesNotOverwriteExistingEnvironment(t *testing.T) {
	t.Setenv("ARGUS_DATA_HOME", t.TempDir())
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, ".env"), []byte("MODE=development\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(directory, config.Project{ProjectID: "project-id", ProjectName: "xenon", Environment: "prod"}); err != nil {
		t.Fatal(err)
	}
	client := &initClient{environmentExists: true}
	app := &application{
		client: client,
		out:    &bytes.Buffer{},
		cwd:    func() (string, error) { return directory, nil },
		discoverProject: func(string) (project.Discovery, error) {
			return project.Discovery{Root: directory, Repository: "owner/xenon", Name: "xenon"}, nil
		},
	}
	command := app.initCommand()
	err := command.RunE(command, []string{"prod"})
	if err == nil || !strings.Contains(err.Error(), "use `argus push prod`") {
		t.Fatalf("unexpected error: %v", err)
	}
	if client.pushEnvironment != "" || client.initCalls != 0 {
		t.Fatalf("client = %#v", client)
	}
}

func TestPullCommandReplacesGet(t *testing.T) {
	root := (&application{}).rootCommand()
	foundPull := false
	for _, command := range root.Commands() {
		switch command.Name() {
		case "pull":
			foundPull = true
		case "get":
			t.Fatal("get command should no longer be registered")
		}
	}
	if !foundPull {
		t.Fatal("pull command is not registered")
	}
}

func TestPullBackupBehavior(t *testing.T) {
	for _, test := range []struct {
		name        string
		localBefore string
		wantBackups int
	}{
		{name: "untouched pulled file", wantBackups: 0},
		{name: "changed local value", localBefore: "MODE=custom-local-value\nPORT=3000\n", wantBackups: 1},
		{name: "extra local variable", localBefore: "MODE=development\nPORT=3000\nEXTRA=local\n", wantBackups: 1},
		{name: "missing local variable", localBefore: "MODE=development\n", wantBackups: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("ARGUS_DATA_HOME", t.TempDir())
			directory := t.TempDir()
			if err := config.Save(directory, config.Project{ProjectID: "project-id", ProjectName: "demo"}); err != nil {
				t.Fatal(err)
			}
			app := &application{
				client: &pullClient{environments: map[string]map[string]string{
					"dev":  {"MODE": "development", "PORT": "3000"},
					"prod": {"MODE": "production"},
				}},
				out: &bytes.Buffer{},
				cwd: func() (string, error) { return directory, nil },
				now: func() time.Time { return time.Date(2026, 8, 4, 12, 0, 0, 0, time.UTC) },
			}
			if err := app.pullCommand().RunE(app.pullCommand(), []string{"dev"}); err != nil {
				t.Fatal(err)
			}
			if test.localBefore != "" {
				if err := os.WriteFile(filepath.Join(directory, ".env"), []byte(test.localBefore), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := app.pullCommand().RunE(app.pullCommand(), []string{"prod"}); err != nil {
				t.Fatal(err)
			}
			backups, err := filepath.Glob(filepath.Join(directory, ".env.backup.*"))
			if err != nil {
				t.Fatal(err)
			}
			if len(backups) != test.wantBackups {
				t.Fatalf("backups = %v", backups)
			}
			values, err := dotenv.Read(directory)
			if err != nil || values["MODE"] != "production" {
				t.Fatalf("values=%#v err=%v", values, err)
			}
		})
	}
}

func TestWorkflowCommandsAreRegistered(t *testing.T) {
	root := (&application{}).rootCommand()
	for _, path := range [][]string{{"status"}, {"diff"}, {"delete"}, {"rename"}, {"share"}, {"project", "link"}, {"project", "rename"}, {"project", "share"}, {"project", "members"}, {"project", "role"}, {"project", "unshare"}, {"invites"}, {"invites", "accept"}, {"invites", "decline"}} {
		command, _, err := root.Find(path)
		if err != nil || command.Name() != path[len(path)-1] {
			t.Fatalf("command %v was not registered: command=%v err=%v", path, command, err)
		}
	}
}

func TestStatusReportsMatchingEnvironment(t *testing.T) {
	t.Setenv("ARGUS_DATA_HOME", t.TempDir())
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, ".env"), []byte("PORT=3000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.Save(directory, config.Project{ProjectID: "project-id", ProjectName: "demo", Environment: "dev"}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	app := &application{client: &comparisonClient{remote: map[string]string{"PORT": "3000"}}, out: &output, cwd: func() (string, error) { return directory, nil }}
	command := app.statusCommand()
	if err := command.RunE(command, nil); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); !strings.Contains(got, "Project: demo") || !strings.Contains(got, "Environment: dev") || !strings.Contains(got, "in sync") {
		t.Fatalf("output = %q", got)
	}
}

func TestHistoryUsesCurrentProject(t *testing.T) {
	t.Setenv("ARGUS_DATA_HOME", t.TempDir())
	directory := t.TempDir()
	if err := config.Save(directory, config.Project{ProjectID: "current-id", ProjectName: "current"}); err != nil {
		t.Fatal(err)
	}
	client := &historyClient{}
	app := &application{client: client, out: &bytes.Buffer{}, cwd: func() (string, error) { return directory, nil }}
	command := app.historyCommand()
	if err := command.RunE(command, nil); err != nil {
		t.Fatal(err)
	}
	if client.projectID != "current-id" {
		t.Fatalf("projectID = %q", client.projectID)
	}
}

func TestHistoryUsesNamedProjectWithoutCurrentDirectory(t *testing.T) {
	client := &historyClient{projects: []api.Project{{ID: "named-id", Name: "portfolio"}}}
	app := &application{
		client: client,
		out:    &bytes.Buffer{},
		cwd: func() (string, error) {
			t.Fatal("named project history should not inspect the current directory")
			return "", nil
		},
	}
	command := app.historyCommand()
	if err := command.RunE(command, []string{"Portfolio"}); err != nil {
		t.Fatal(err)
	}
	if client.projectID != "named-id" {
		t.Fatalf("projectID = %q", client.projectID)
	}
}

func TestRootDoesNotIncludeCompletionCommand(t *testing.T) {
	root := (&application{}).rootCommand()
	for _, command := range root.Commands() {
		if command.Name() == "completion" {
			t.Fatal("completion command should not be registered")
		}
	}
}

func TestRootHelpShowsSharingWorkflow(t *testing.T) {
	var output bytes.Buffer
	app := &application{out: &output, errOut: &output}
	root := app.rootCommand()
	root.SetArgs([]string{"help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"argus share portfolio octocat", "argus project members portfolio", "argus invites accept <id>", "Link and share projects; manage members"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("help does not contain %q:\n%s", want, output.String())
		}
	}
}

func TestRootHelpGroupsCommandsByWorkflow(t *testing.T) {
	var output bytes.Buffer
	app := &application{out: &output, errOut: &output}
	root := app.rootCommand()
	root.SetArgs([]string{"help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	help := output.String()
	for _, heading := range []string{"Account Commands:", "Project & Collaboration Commands:", "Environment Commands:", "Variable Commands:", "Activity Commands:", "Help Commands:"} {
		if !strings.Contains(help, heading) {
			t.Fatalf("help does not contain category %q:\n%s", heading, help)
		}
	}
	commands := []string{"auth", "whoami", "logout", "init", "project", "share", "list", "invites", "destroy", "push", "pull", "status", "diff", "rename", "remove", "set", "delete", "history"}
	previous := -1
	for _, name := range commands {
		position := strings.Index(help, "  "+name)
		if position == -1 {
			t.Fatalf("help does not contain command %q:\n%s", name, help)
		}
		if position <= previous {
			t.Fatalf("command %q is out of workflow order:\n%s", name, help)
		}
		previous = position
	}
}

func TestAuthDoesNotAuthenticateTwice(t *testing.T) {
	var output bytes.Buffer
	client := &authenticationClient{user: api.User{Username: "octocat"}}
	app := &application{client: client, out: &output}
	command := app.authCommand()
	if err := command.RunE(command, nil); err != nil {
		t.Fatal(err)
	}
	if client.authenticateCalls != 0 {
		t.Fatalf("Authenticate called %d times", client.authenticateCalls)
	}
	if got := output.String(); got != "Already authenticated as octocat.\n" {
		t.Fatalf("output = %q", got)
	}
}

func TestAuthDoesNotInspectCurrentDirectory(t *testing.T) {
	client := &authenticationClient{user: api.User{Username: "octocat"}}
	app := &application{
		client: client,
		out:    &bytes.Buffer{},
		cwd: func() (string, error) {
			t.Fatal("auth should not inspect the current directory")
			return "", nil
		},
	}
	command := app.authCommand()
	if err := command.RunE(command, nil); err != nil {
		t.Fatal(err)
	}
}

func TestLogoutDoesNotInspectCurrentDirectory(t *testing.T) {
	client := &authenticationClient{}
	app := &application{
		client: client,
		out:    &bytes.Buffer{},
		cwd: func() (string, error) {
			t.Fatal("logout should not inspect the current directory")
			return "", nil
		},
	}
	command := app.logoutCommand()
	if err := command.RunE(command, nil); err != nil {
		t.Fatal(err)
	}
	if client.logoutCalls != 1 {
		t.Fatalf("Logout called %d times", client.logoutCalls)
	}
}

func TestAuthStartsWhenSessionIsMissing(t *testing.T) {
	client := &authenticationClient{whoamiErr: api.ErrUnauthenticated}
	app := &application{client: client, out: &bytes.Buffer{}}
	command := app.authCommand()
	if err := command.RunE(command, nil); err != nil {
		t.Fatal(err)
	}
	if client.authenticateCalls != 1 {
		t.Fatalf("Authenticate called %d times", client.authenticateCalls)
	}
}

func TestWhoAmIPrintsUsername(t *testing.T) {
	var output bytes.Buffer
	client := &authenticationClient{user: api.User{Username: "octocat"}}
	app := &application{client: client, out: &output}
	command := app.whoamiCommand()
	if err := command.RunE(command, nil); err != nil {
		t.Fatal(err)
	}
	if output.String() != "octocat\n" {
		t.Fatalf("output = %q", output.String())
	}
}

func TestProjectContextMatchesGitHubRemoteAutomatically(t *testing.T) {
	t.Setenv("ARGUS_DATA_HOME", t.TempDir())
	repositoryRoot := t.TempDir()
	workingDirectory := repositoryRoot
	client := &projectListClient{projects: []api.Project{{ID: "project-id", Name: "nooreyah", Repository: "ESHAYAT102/nooreyah"}}}
	app := &application{
		client: client,
		cwd:    func() (string, error) { return workingDirectory, nil },
		discoverProject: func(string) (project.Discovery, error) {
			return project.Discovery{Root: repositoryRoot, Repository: "eshayat102/nooreyah", Name: "nooreyah"}, nil
		},
	}
	directory, metadata, err := app.projectContext(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if directory != repositoryRoot || metadata.ProjectID != "project-id" {
		t.Fatalf("directory=%q metadata=%#v", directory, metadata)
	}
	saved, err := config.Load(repositoryRoot)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ProjectID != "project-id" {
		t.Fatalf("saved metadata=%#v", saved)
	}
}

func TestProjectContextExplainsUninitializedRepository(t *testing.T) {
	t.Setenv("ARGUS_DATA_HOME", t.TempDir())
	repositoryRoot := t.TempDir()
	app := &application{
		client: &projectListClient{},
		cwd:    func() (string, error) { return repositoryRoot, nil },
		discoverProject: func(string) (project.Discovery, error) {
			return project.Discovery{Root: repositoryRoot, Repository: "owner/repository", Name: "repository"}, nil
		},
	}
	_, _, err := app.projectContext(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "GitHub repository \"owner/repository\" is not initialized") {
		t.Fatalf("unexpected error: %v", err)
	}
}
