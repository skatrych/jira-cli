package create

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/AlecAivazis/survey/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/ankitpokhrel/jira-cli/api"
	"github.com/ankitpokhrel/jira-cli/internal/cmdcommon"
	"github.com/ankitpokhrel/jira-cli/internal/cmdutil"
	"github.com/ankitpokhrel/jira-cli/internal/query"
	"github.com/ankitpokhrel/jira-cli/pkg/jira"
	"github.com/ankitpokhrel/jira-cli/pkg/surveyext"
	"github.com/ankitpokhrel/jira-cli/pkg/tui"
)

const (
	helpText = `Create an issue in a given project with minimal information.`
	examples = `$ jira issue create

# Create issue in the configured project
$ jira issue create -tBug -s"New Bug" -yHigh -lbug -lurgent -b"Bug description"

# Create issue in another project
$ jira issue create -pPRJ -tBug -yHigh -s"New Bug" -b$'Bug description\n\nSome more text'

# Create issue and set custom fields
# See https://github.com/ankitpokhrel/jira-cli/discussions/346
$ jira issue create -tStory -s"Issue with custom fields" --custom story-points=3

# Load description from template file
$ jira issue create --template /path/to/template.tmpl

# Get description from standard input
$ jira issue create --template -

# Create issue in the configured project with JSON output
$ jira issue create --raw

# Or, use pipe to read input directly from standard input
$ echo "Description from stdin" | jira issue create -s"Summary" -tTask

# For issue description, the flag --body/-b takes precedence over the --template flag
# The example below will add "Body from flag" as an issue description
$ jira issue create -tTask -sSummary -b"Body from flag" --template /path/to/template.tpl`

	flagRaw = "raw"
)

// NewCmdCreate is a create command.
func NewCmdCreate() *cobra.Command {
	cmd := cobra.Command{
		Use:     "create",
		Short:   "Create an issue in a project",
		Long:    helpText,
		Example: examples,
		Run:     create,
	}

	cmd.Flags().Bool(flagRaw, false, "Print output in JSON format")

	return &cmd
}

// SetFlags sets flags supported by create command.
func SetFlags(cmd *cobra.Command) {
	cmdcommon.SetCreateFlags(cmd, "Issue")
}

func create(cmd *cobra.Command, _ []string) {
	server := viper.GetString("server")
	project := viper.GetString("project.key")
	projectType := viper.GetString("project.type")
	installation := viper.GetString("installation")

	params := parseFlags(cmd.Flags())
	client := api.DefaultClient(params.Debug)
	cc := createCmd{
		client: client,
		params: params,
	}

	if cc.isNonInteractive() || cc.params.NoInput || tui.IsDumbTerminal() {
		cc.params.NoInput = true

		if cc.isMandatoryParamsMissing() {
			cmdutil.Failed(
				"Params `--summary` and `--type` is mandatory when using a non-interactive mode",
			)
		}
	}

	cmdutil.ExitIfError(cc.setIssueTypes())
	cmdutil.ExitIfError(cc.askQuestions())

	// Load create metadata after issue type is finalized so we can:
	// - prompt for required custom fields in interactive mode
	// - fail early in no-input mode with a clear error
	// - allow passing `--custom customfield_XXXXX=value` without prior config
	metaFields, err := cc.getCreateMetaIssueTypeFields(project)
	if err == nil && len(metaFields) > 0 {
		cmdutil.ExitIfError(cc.promptForMissingRequiredFields(metaFields))
	} else if err != nil && cc.params.NoInput && !isCreateMetaBlocked(err) {
		// In non-interactive flows, createmeta failures can be confusing, but we still
		// want to avoid a surprise server-side validation error when required fields exist.
		cmdutil.ExitIfError(err)
	}

	if !params.NoInput {
		err := cmdcommon.HandleNoInput(params)
		cmdutil.ExitIfError(err)
	}

	params.Reporter = cmdcommon.GetRelevantUser(client, project, params.Reporter)
	params.Assignee = cmdcommon.GetRelevantUser(client, project, params.Assignee)

	issue, err := func() (*jira.CreateResponse, error) {
		for attempt := 0; attempt < 2; attempt++ {
			cr := jira.CreateRequest{
				Project:          project,
				IssueType:        params.IssueType,
				ParentIssueKey:   params.ParentIssueKey,
				Summary:          params.Summary,
				Body:             params.Body,
				Reporter:         params.Reporter,
				Assignee:         params.Assignee,
				Priority:         params.Priority,
				Labels:           params.Labels,
				Components:       params.Components,
				FixVersions:      params.FixVersions,
				AffectsVersions:  params.AffectsVersions,
				OriginalEstimate: params.OriginalEstimate,
				CustomFields:     params.CustomFields,
				EpicField:        viper.GetString("epic.link"),
			}
			cr.ForProjectType(projectType)
			cr.ForInstallationType(installation)
			cr.WithCustomFields(cmdcommon.MergeCreateMetaAndConfiguredFields(metaFields))
			if configuredCustomFields, err := cmdcommon.GetConfiguredCustomFields(); err == nil {
				cmdcommon.ValidateCustomFields(cr.CustomFields, configuredCustomFields)
			}

			if handle := cmdutil.GetSubtaskHandle(params.IssueType, cc.issueTypes); handle != "" {
				cr.SubtaskField = handle
			}

			s := cmdutil.Info("Creating an issue...")
			resp, err := client.CreateV2(&cr)
			s.Stop()
			if err == nil {
				return resp, nil
			}

			// If Jira returns 400 with missing required fields, prompt for them and retry.
			if attempt == 0 && !params.NoInput {
				cmdutil.Warn("Jira rejected create request. Prompting for required fields and retrying...")
				updated, perr := cc.promptForMissingFieldsFromCreateError(err)
				if perr != nil {
					return nil, perr
				}
				if updated {
					continue
				}
			}

			return nil, err
		}
		return nil, fmt.Errorf("unable to create issue after retry")
	}()

	cmdutil.ExitIfError(err)

	jsonFlag, err := cmd.Flags().GetBool(flagRaw)
	cmdutil.ExitIfError(err)
	if jsonFlag {
		jsonData, err := json.Marshal(issue)
		cmdutil.ExitIfError(err)
		fmt.Println(string(jsonData))
		return
	}

	cmdutil.Success("Issue created\n%s", cmdutil.GenerateServerBrowseURL(server, issue.Key))

	if web, _ := cmd.Flags().GetBool("web"); web {
		err := cmdutil.Navigate(server, issue.Key)
		cmdutil.ExitIfError(err)
	}
}

type createCmd struct {
	client     *jira.Client
	issueTypes []*jira.IssueType
	params     *cmdcommon.CreateParams
}

func isCreateMetaBlocked(err error) bool {
	e, ok := err.(*jira.ErrUnexpectedResponse)
	return ok && e.StatusCode == 404
}

func (cc *createCmd) getCreateMetaIssueTypeFields(project string) (map[string]jira.IssueTypeField, error) {
	if cc.params.IssueType == "" {
		return nil, fmt.Errorf("issue type is required to load create metadata")
	}
	resp, err := cc.client.GetCreateMeta(&jira.CreateMetaRequest{
		Projects:       project,
		IssueTypeNames: cc.params.IssueType,
		Expand:         "projects.issuetypes.fields",
	})
	if err != nil {
		return nil, err
	}
	for _, p := range resp.Projects {
		if !strings.EqualFold(p.Key, project) {
			continue
		}
		for _, it := range p.IssueTypes {
			if strings.EqualFold(it.Name, cc.params.IssueType) || strings.EqualFold(it.Handle, cc.params.IssueType) {
				return it.Fields, nil
			}
		}
	}
	return nil, fmt.Errorf("unable to load create metadata for issue type %q", cc.params.IssueType)
}

func (cc *createCmd) promptForMissingFieldsFromCreateError(err error) (bool, error) {
	e, ok := err.(*jira.ErrUnexpectedResponse)
	if !ok || e.StatusCode != 400 || len(e.Body.Errors) == 0 {
		return false, nil
	}

	missing := make([]struct {
		Key  string
		Name string
		Msg  string
	}, 0)

	for k, v := range e.Body.Errors {
		// Most Jira required custom fields show up as:
		//   customfield_12144: Add value for ownership
		if !strings.HasPrefix(strings.ToLower(k), "customfield_") {
			continue
		}
		msgLower := strings.ToLower(v)
		if !strings.Contains(msgLower, "add value") && !strings.Contains(msgLower, "required") && !strings.Contains(msgLower, "specify a value") {
			continue
		}

		name := k
		if parts := strings.Split(v, " for "); len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
			name = strings.TrimSpace(parts[1])
		}
		missing = append(missing, struct {
			Key  string
			Name string
			Msg  string
		}{Key: k, Name: name, Msg: v})
	}

	if len(missing) == 0 {
		return false, nil
	}

	for _, f := range missing {
		ans := struct{ Val string }{}
		q := &survey.Question{
			Name: "val",
			Prompt: &survey.Input{
				Message: fmt.Sprintf("%s (required)", f.Name),
				Help:    fmt.Sprintf("%s: %s", f.Key, f.Msg),
			},
			Validate: survey.Required,
		}
		if err := survey.Ask([]*survey.Question{q}, &ans); err != nil {
			return false, err
		}
		if cc.params.CustomFields == nil {
			cc.params.CustomFields = make(map[string]string)
		}
		cc.params.CustomFields[f.Key] = ans.Val
	}

	return true, nil
}

func (cc *createCmd) promptForMissingRequiredFields(fields map[string]jira.IssueTypeField) error {
	missing := cc.missingRequiredFields(fields)
	if len(missing) == 0 {
		return nil
	}

	if cc.params.NoInput {
		names := make([]string, 0, len(missing))
		for _, f := range missing {
			names = append(names, fmt.Sprintf("%s (%s)", f.Name, f.Key))
		}
		return fmt.Errorf(
			"missing required field(s): %s\nProvide them via --custom (by field name, or by key like --custom %s=value).",
			strings.Join(names, ", "),
			missing[0].Key,
		)
	}

	// Interactive: ask for values for missing required fields and store them as custom fields.
	for _, f := range missing {
		ans := struct{ Val string }{}
		q := &survey.Question{
			Name: "val",
			Prompt: &survey.Input{
				Message: fmt.Sprintf("%s (required)", f.Name),
				Help:    fmt.Sprintf("Field key: %s", f.Key),
			},
			Validate: survey.Required,
		}
		if err := survey.Ask([]*survey.Question{q}, &ans); err != nil {
			return err
		}
		if cc.params.CustomFields == nil {
			cc.params.CustomFields = make(map[string]string)
		}
		cc.params.CustomFields[f.Key] = ans.Val
	}
	return nil
}

func (cc *createCmd) missingRequiredFields(fields map[string]jira.IssueTypeField) []jira.IssueTypeField {
	out := make([]jira.IssueTypeField, 0)
	for key, f := range fields {
		if !f.Required {
			continue
		}

		switch strings.ToLower(key) {
		case "project", "issuetype":
			continue
		case "summary":
			if cc.params.Summary == "" {
				out = append(out, f)
			}
			continue
		case "description":
			if cc.params.Body == "" {
				out = append(out, f)
			}
			continue
		case "parent":
			if cc.params.ParentIssueKey == "" {
				out = append(out, f)
			}
			continue
		case "priority":
			if cc.params.Priority == "" {
				out = append(out, f)
			}
			continue
		}

		// For custom fields and any other required fields exposed via createmeta,
		// allow specifying via `--custom` either by normalized name or by key.
		if !cmdcommon.HasCustomFieldValue(cc.params.CustomFields, f) {
			out = append(out, f)
		}
	}
	return out
}

func (cc *createCmd) setIssueTypes() error {
	issueTypes := make([]*jira.IssueType, 0)
	availableTypes, ok := viper.Get("issue.types").([]interface{})
	if !ok {
		return fmt.Errorf("invalid issue types in config")
	}
	for _, at := range availableTypes {
		tp := at.(map[string]interface{})
		name := tp["name"].(string)
		handle, _ := tp["handle"].(string)
		if handle == jira.IssueTypeEpic || name == jira.IssueTypeEpic {
			continue
		}
		issueTypes = append(issueTypes, &jira.IssueType{
			ID:      tp["id"].(string),
			Name:    name,
			Handle:  handle,
			Subtask: tp["subtask"].(bool),
		})
	}
	cc.issueTypes = issueTypes

	return nil
}

func (cc *createCmd) getIssueType() *survey.Question {
	var qs *survey.Question

	if cc.params.IssueType == "" {
		var options []string
		for _, t := range cc.issueTypes {
			if t.Handle != "" && t.Handle != t.Name {
				options = append(options, fmt.Sprintf("%s (%s)", t.Name, t.Handle))
			} else {
				options = append(options, t.Name)
			}
		}

		qs = &survey.Question{
			Name: "issueType",
			Prompt: &survey.Select{
				Message: "Issue type",
				Options: options,
			},
			Validate: survey.Required,
		}
	}

	return qs
}

func (cc *createCmd) askQuestions() error {
	it := cc.getIssueType()
	if it != nil {
		ans := struct{ IssueType string }{}
		err := survey.Ask([]*survey.Question{it}, &ans)
		if err != nil {
			return err
		}

		if cc.params.IssueType == "" {
			for _, t := range cc.issueTypes {
				if t.Handle != "" && fmt.Sprintf("%s (%s)", t.Name, t.Handle) == ans.IssueType {
					cc.params.IssueType = t.Handle
				} else if t.Name == ans.IssueType {
					cc.params.IssueType = t.Name
				}
			}
		}
	}

	qs := cc.getRemainingQuestions()
	if len(qs) == 0 {
		return nil
	}

	ans := struct{ ParentIssueKey, Summary, Body string }{}
	err := survey.Ask(qs, &ans)
	if err != nil {
		return err
	}

	project := viper.GetString("project.key")

	if cc.params.ParentIssueKey == "" {
		cc.params.ParentIssueKey = cmdutil.GetJiraIssueKey(project, ans.ParentIssueKey)
	} else {
		cc.params.ParentIssueKey = cmdutil.GetJiraIssueKey(project, cc.params.ParentIssueKey)
	}

	if cc.params.Summary == "" {
		cc.params.Summary = ans.Summary
	}
	if cc.params.Body == "" {
		cc.params.Body = ans.Body
	}

	return nil
}

func (cc *createCmd) getRemainingQuestions() []*survey.Question {
	var qs []*survey.Question

	if cc.params.ParentIssueKey == "" {
		for _, t := range cc.issueTypes {
			if t.Subtask && (t.Name == cc.params.IssueType || (t.Handle != "" && t.Handle == cc.params.IssueType)) {
				qs = append(qs, &survey.Question{
					Name:     "parentIssueKey",
					Prompt:   &survey.Input{Message: "Parent issue key"},
					Validate: survey.Required,
				})
			}
		}
	}

	if cc.params.Summary == "" {
		qs = append(qs, &survey.Question{
			Name:     "summary",
			Prompt:   &survey.Input{Message: "Summary"},
			Validate: survey.Required,
		})
	}

	var defaultBody string

	if cc.params.Template != "" || cmdutil.StdinHasData() {
		b, err := cmdutil.ReadFile(cc.params.Template)
		if err != nil {
			cmdutil.Failed("Error: %s", err)
		}
		defaultBody = string(b)
	}

	if cc.params.NoInput {
		if cc.params.Body == "" {
			cc.params.Body = defaultBody
		}
		return qs
	}

	if cc.params.Body == "" {
		qs = append(qs, &survey.Question{
			Name: "body",
			Prompt: &surveyext.JiraEditor{
				Editor: &survey.Editor{
					Message:       "Description",
					Default:       defaultBody,
					HideDefault:   true,
					AppendDefault: true,
				},
				BlankAllowed: true,
			},
		})
	}

	return qs
}

func (cc *createCmd) isNonInteractive() bool {
	return cmdutil.StdinHasData() || cc.params.Template == "-"
}

func (cc *createCmd) isMandatoryParamsMissing() bool {
	return cc.params.Summary == "" || cc.params.IssueType == ""
}

func parseFlags(flags query.FlagParser) *cmdcommon.CreateParams {
	issueType, err := flags.GetString("type")
	cmdutil.ExitIfError(err)

	parentIssueKey, err := flags.GetString("parent")
	cmdutil.ExitIfError(err)

	summary, err := flags.GetString("summary")
	cmdutil.ExitIfError(err)

	body, err := flags.GetString("body")
	cmdutil.ExitIfError(err)

	priority, err := flags.GetString("priority")
	cmdutil.ExitIfError(err)

	reporter, err := flags.GetString("reporter")
	cmdutil.ExitIfError(err)

	assignee, err := flags.GetString("assignee")
	cmdutil.ExitIfError(err)

	labels, err := flags.GetStringArray("label")
	cmdutil.ExitIfError(err)

	components, err := flags.GetStringArray("component")
	cmdutil.ExitIfError(err)

	fixVersions, err := flags.GetStringArray("fix-version")
	cmdutil.ExitIfError(err)

	affectsVersions, err := flags.GetStringArray("affects-version")
	cmdutil.ExitIfError(err)

	originalEstimate, err := flags.GetString("original-estimate")
	cmdutil.ExitIfError(err)

	custom, err := flags.GetStringToString("custom")
	cmdutil.ExitIfError(err)

	template, err := flags.GetString("template")
	cmdutil.ExitIfError(err)

	noInput, err := flags.GetBool("no-input")
	cmdutil.ExitIfError(err)

	debug, err := flags.GetBool("debug")
	cmdutil.ExitIfError(err)

	return &cmdcommon.CreateParams{
		IssueType:        issueType,
		ParentIssueKey:   parentIssueKey,
		Summary:          summary,
		Body:             body,
		Priority:         priority,
		Assignee:         assignee,
		Labels:           labels,
		Reporter:         reporter,
		Components:       components,
		FixVersions:      fixVersions,
		AffectsVersions:  affectsVersions,
		OriginalEstimate: originalEstimate,
		CustomFields:     custom,
		Template:         template,
		NoInput:          noInput,
		Debug:            debug,
	}
}
