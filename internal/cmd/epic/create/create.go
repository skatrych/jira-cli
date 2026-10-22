package create

import (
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
	helpText = `Create an epic in a given project with minimal information.`
	examples = `$ jira epic create

# Create epic in the configured project
$ jira epic create -n"Epic epic" -s"Everything" -yHigh -lbug -lurgent -b"Bug description"

# Create epic in another project
$ jira epic create -pPRJ -n"Amazing epic" -yHigh -s"New Bug" -b$'Bug description\n\nSome more text'

# Create epic and set custom fields
# See https://github.com/ankitpokhrel/jira-cli/discussions/346
$ jira epic create -n"Epic with custom fields" --custom story-points=3`
)

// NewCmdCreate is a create command.
func NewCmdCreate() *cobra.Command {
	return &cobra.Command{
		Use:     "create",
		Short:   "Create an epic in a project",
		Long:    helpText,
		Example: examples,
		Run:     create,
	}
}

// SetFlags sets flags supported by create command.
func SetFlags(cmd *cobra.Command) {
	cmdcommon.SetCreateFlags(cmd, "Epic")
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
				"Params `--summary` and `--name` is mandatory when using a non-interactive mode",
			)
		}
	}

	qs := cc.getQuestions(projectType)
	if len(qs) > 0 {
		ans := struct{ Name, Summary, Body, Action string }{}
		err := survey.Ask(qs, &ans)
		cmdutil.ExitIfError(err)

		if params.Name == "" {
			params.Name = ans.Name
		}
		if params.Summary == "" {
			params.Summary = ans.Summary
		}
		if params.Body == "" {
			params.Body = ans.Body
		}
	}

	metaFields, err := cc.getCreateMetaIssueTypeFields(project)
	if err == nil && len(metaFields) > 0 {
		cmdutil.ExitIfError(cc.promptForMissingRequiredFields(metaFields))
	} else if err != nil && cc.params.NoInput && !isCreateMetaBlocked(err) {
		cmdutil.ExitIfError(err)
	}

	if !params.NoInput {
		err := cmdcommon.HandleNoInput(params)
		cmdutil.ExitIfError(err)
	}

	params.Reporter = cmdcommon.GetRelevantUser(client, project, params.Reporter)
	params.Assignee = cmdcommon.GetRelevantUser(client, project, params.Assignee)

	key, err := func() (string, error) {
		for attempt := 0; attempt < 2; attempt++ {
			cr := jira.CreateRequest{
				Project:         project,
				IssueType:       jira.IssueTypeEpic,
				Summary:         params.Summary,
				Body:            params.Body,
				Reporter:        params.Reporter,
				Assignee:        params.Assignee,
				Priority:        params.Priority,
				Labels:          params.Labels,
				Components:      params.Components,
				FixVersions:     params.FixVersions,
				AffectsVersions: params.AffectsVersions,
				CustomFields:    params.CustomFields,
				EpicField:       viper.GetString("epic.name"),
			}
			if projectType != jira.ProjectTypeNextGen {
				cr.Name = params.Name
			}
			cr.ForProjectType(projectType)
			cr.ForInstallationType(installation)
			cr.WithCustomFields(cmdcommon.MergeCreateMetaAndConfiguredFields(metaFields))
			if configuredCustomFields, err := cmdcommon.GetConfiguredCustomFields(); err == nil {
				cmdcommon.ValidateCustomFields(cr.CustomFields, configuredCustomFields)
			}

			s := cmdutil.Info("Creating an epic...")
			resp, err := client.CreateV2(&cr)
			s.Stop()
			if err == nil {
				return resp.Key, nil
			}

			if attempt == 0 && !params.NoInput {
				cmdutil.Warn("Jira rejected create request. Prompting for required fields and retrying...")
				updated, perr := cc.promptForMissingFieldsFromCreateError(err)
				if perr != nil {
					return "", perr
				}
				if updated {
					continue
				}
			}

			return "", err
		}
		return "", fmt.Errorf("unable to create epic after retry")
	}()

	cmdutil.ExitIfError(err)
	cmdutil.Success("Epic created\n%s", cmdutil.GenerateServerBrowseURL(server, key))

	if web, _ := cmd.Flags().GetBool("web"); web {
		err := cmdutil.Navigate(server, key)
		cmdutil.ExitIfError(err)
	}
}

func (cc *createCmd) getQuestions(projectType string) []*survey.Question {
	var qs []*survey.Question

	if cc.params.Name == "" && projectType != jira.ProjectTypeNextGen {
		qs = append(qs, &survey.Question{
			Name:     "name",
			Prompt:   &survey.Input{Message: "Epic name"},
			Validate: survey.Required,
		})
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

type createCmd struct {
	client *jira.Client
	params *cmdcommon.CreateParams
}

func isCreateMetaBlocked(err error) bool {
	e, ok := err.(*jira.ErrUnexpectedResponse)
	return ok && e.StatusCode == 404
}

func (cc *createCmd) getCreateMetaIssueTypeFields(project string) (map[string]jira.IssueTypeField, error) {
	resp, err := cc.client.GetCreateMeta(&jira.CreateMetaRequest{
		Projects:       project,
		IssueTypeNames: jira.IssueTypeEpic,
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
			if strings.EqualFold(it.Name, jira.IssueTypeEpic) || strings.EqualFold(it.Handle, jira.IssueTypeEpic) {
				return it.Fields, nil
			}
		}
	}
	return nil, fmt.Errorf("unable to load create metadata for issue type %q", jira.IssueTypeEpic)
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
		}

		if !cmdcommon.HasCustomFieldValue(cc.params.CustomFields, f) {
			out = append(out, f)
		}
	}
	return out
}

func (cc *createCmd) isNonInteractive() bool {
	return cmdutil.StdinHasData() || cc.params.Template == "-"
}

func (cc *createCmd) isMandatoryParamsMissing() bool {
	return cc.params.Summary == "" || cc.params.Name == ""
}

func parseFlags(flags query.FlagParser) *cmdcommon.CreateParams {
	name, err := flags.GetString("name")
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

	custom, err := flags.GetStringToString("custom")
	cmdutil.ExitIfError(err)

	template, err := flags.GetString("template")
	cmdutil.ExitIfError(err)

	noInput, err := flags.GetBool("no-input")
	cmdutil.ExitIfError(err)

	debug, err := flags.GetBool("debug")
	cmdutil.ExitIfError(err)

	return &cmdcommon.CreateParams{
		Name:            name,
		Summary:         summary,
		Body:            body,
		Priority:        priority,
		Reporter:        reporter,
		Assignee:        assignee,
		Labels:          labels,
		Components:      components,
		FixVersions:     fixVersions,
		AffectsVersions: affectsVersions,
		CustomFields:    custom,
		Template:        template,
		NoInput:         noInput,
		Debug:           debug,
	}
}
