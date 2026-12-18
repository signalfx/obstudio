package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/skillpackage"
	"github.com/spf13/cobra"
)

func newRulesCmd() *cobra.Command {
	root := &cobra.Command{Use: "rules", Short: "Import or validate an organization rules file"}
	var project string
	importCommand := &cobra.Command{
		Use: "import FILE", Short: "Validate and import one DSL file into the current project", Args: cobra.ExactArgs(1),
		Long: "Validate a YAML/JSON organization rules file, then replace .obstudio/rules.yaml in the selected project. This command uses no LLM. Convert prose to the supported DSL before importing.",
		RunE: func(cmd *cobra.Command, args []string) error {
			data, err := readCommandFile(args[0], organizationrules.MaxBytes)
			if err != nil {
				return err
			}
			file, destination, err := skillpackage.Import(project, data)
			if err != nil {
				return err
			}
			return printJSON(cmd.OutOrStdout(), map[string]any{"status": "imported", "path": destination, "rules": len(file.Rules), "guidance": len(file.Guidance), "sha256": file.Hash})
		},
	}
	importCommand.Flags().StringVar(&project, "project", ".", "Destination project directory")
	validateCommand := &cobra.Command{
		Use: "validate FILE", Short: "Check DSL syntax, supported checks and field relationships", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			data, err := readCommandFile(args[0], organizationrules.MaxBytes)
			if err != nil {
				return err
			}
			file, err := organizationrules.Validate(data)
			if err != nil {
				return err
			}
			return printJSON(cmd.OutOrStdout(), map[string]any{"status": "valid", "rules": len(file.Rules), "guidance": len(file.Guidance), "sha256": file.Hash})
		},
	}
	root.AddCommand(importCommand, validateCommand)
	root.AddCommand(newRulesConvertCmd(), newRulesModelsCmd())
	root.AddCommand(newRulesSourceCmd(), newRulesStatusCmd(), newRulesResolveCmd(), newRulesConnectionsCmd())
	root.AddCommand(newRulesExecutionCommands()...)
	root.AddCommand(newRulesReviewCmd())
	root.AddCommand(newRulesCICmd(), newRulesEvidenceCmd(), newRulesRuntimeEvidenceCmd())
	return root
}

func newSkillsCmd() *cobra.Command {
	root := &cobra.Command{Use: "skills", Short: "Package skills with organization rules"}
	var project, rulesPath, skillsPath, output string
	build := &cobra.Command{
		Use: "build", Short: "Build a portable ZIP containing skills and one validated rules file", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if rulesPath == "" {
				rulesPath = filepath.Join(project, filepath.FromSlash(organizationrules.ProjectPath))
			}
			if output == "" {
				output = filepath.Join(project, "organization-skills.zip")
			}
			if !strings.EqualFold(filepath.Ext(output), ".zip") {
				return errors.New("package output must end in .zip")
			}
			rules, err := readCommandFile(rulesPath, organizationrules.MaxBytes)
			if err != nil {
				return fmt.Errorf("read organization rules (use obstudio rules import FILE or --rules FILE): %w", err)
			}
			if sameCommandPath(rulesPath, output) {
				return errors.New("package output must differ from the rules input")
			}
			if skillsPath != "" {
				absolute, absErr := filepath.Abs(skillsPath)
				if absErr != nil {
					return absErr
				}
				resolved, resolveErr := filepath.EvalSymlinks(absolute)
				if resolveErr != nil {
					return resolveErr
				}
				out, absErr := resolvedCommandPath(output)
				if absErr != nil {
					return absErr
				}
				if relative, relErr := filepath.Rel(resolved, out); relErr == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
					return errors.New("write the ZIP outside the skill source directory")
				}
			}
			source, closeSource, err := openSkillSource(skillsPath)
			if err != nil {
				return err
			}
			defer closeSource()
			data, err := skillpackage.Build(source, rules, version)
			if err != nil {
				return err
			}
			if err := skillpackage.WriteArchive(output, data); err != nil {
				return err
			}
			absolute, err := filepath.Abs(output)
			if err != nil {
				return err
			}
			return printJSON(cmd.OutOrStdout(), map[string]any{"status": "built", "path": absolute, "sha256": organizationrules.Digest(data)})
		},
	}
	build.Flags().StringVar(&project, "project", ".", "Project containing .obstudio/rules.yaml")
	build.Flags().StringVar(&rulesPath, "rules", "", "Rules file (default: project .obstudio/rules.yaml)")
	build.Flags().StringVar(&skillsPath, "skills", "", "Skill source directory (default: bundled Studio skills)")
	build.Flags().StringVar(&output, "output", "", "Output ZIP (default: project organization-skills.zip)")
	root.AddCommand(build)
	return root
}

func installSkillsPackage(cmd *cobra.Command, filename, project string, targets []string) error {
	data, err := readCommandFile(filename, skillpackage.MaxArchiveBytes)
	if err != nil {
		return err
	}
	pkg, err := skillpackage.Read(data)
	if err != nil {
		return err
	}
	return installPreparedSkills(cmd, project, pkg, targets)
}

func installSkillsSource(cmd *cobra.Command, rulesPath, skillsPath, project string, targets []string) error {
	rules, err := readCommandFile(rulesPath, organizationrules.MaxBytes)
	if err != nil {
		return err
	}
	source, closeSource, err := openSkillSource(skillsPath)
	if err != nil {
		return err
	}
	defer closeSource()
	pkg, err := skillpackage.FromSource(source, rules, version)
	if err != nil {
		return err
	}
	result, installErr := skillpackage.InstallReplacingRules(project, pkg, targets)
	return printSkillsInstallResult(cmd, result, installErr)
}

func openSkillSource(directory string) (fs.FS, func(), error) {
	if directory == "" {
		source, err := fs.Sub(embeddedSkills, "_skills")
		return source, func() {}, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, nil, err
	}
	return root.FS(), func() { root.Close() }, nil
}

func installPreparedSkills(cmd *cobra.Command, project string, pkg *skillpackage.Package, targets []string) error {
	result, installErr := skillpackage.Install(project, pkg, targets)
	return printSkillsInstallResult(cmd, result, installErr)
}

func printSkillsInstallResult(cmd *cobra.Command, result *skillpackage.InstallResult, installErr error) error {
	if result != nil {
		if err := printJSON(cmd.OutOrStdout(), result); err != nil {
			return errors.Join(installErr, err)
		}
	}
	return installErr
}

func readCommandFile(filename string, limit int64) ([]byte, error) {
	info, err := os.Lstat(filename)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("%s must be a regular file of at most %d bytes", filename, limit)
	}
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds size limit", filename)
	}
	return data, nil
}

func sameCommandPath(a, b string) bool {
	left, leftErr := filepath.Abs(a)
	right, rightErr := filepath.Abs(b)
	if leftErr == nil && rightErr == nil && left == right {
		return true
	}
	li, le := os.Stat(a)
	ri, re := os.Stat(b)
	return le == nil && re == nil && os.SameFile(li, ri)
}

// Resolve existing parents too, so aliases such as macOS /var and /private/var
// cannot place the output ZIP back inside its input tree.
func resolvedCommandPath(name string) (string, error) {
	absolute, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return resolved, err
	}
	parent := filepath.Dir(absolute)
	if parent == absolute {
		return "", err
	}
	resolved, err = resolvedCommandPath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, filepath.Base(absolute)), nil
}

func printJSON(writer io.Writer, value any) error {
	encoder := json.NewEncoder(writer)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
