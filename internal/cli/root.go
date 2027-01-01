// Package cli wires the cobra command tree. Business logic (loading,
// flattening, dispatch) lives in other internal packages — commands here
// only parse flags, load Config, and call into them.
package cli

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/TacoContent/ironstate/internal/config"
	"github.com/TacoContent/ironstate/internal/engine"
	"github.com/TacoContent/ironstate/internal/facts"
	"github.com/TacoContent/ironstate/internal/filters"
	"github.com/TacoContent/ironstate/internal/handlers"
	"github.com/TacoContent/ironstate/internal/model"
	"github.com/TacoContent/ironstate/internal/packages"
	"github.com/TacoContent/ironstate/internal/pathutil"
	"github.com/TacoContent/ironstate/internal/pluginhost"
	"github.com/TacoContent/ironstate/internal/remote"
	"github.com/TacoContent/ironstate/internal/remoteexec/protocol"
	"github.com/TacoContent/ironstate/internal/tasks"
	"github.com/TacoContent/ironstate/internal/template"
	"github.com/TacoContent/ironstate/internal/ui"
)

// Execute builds and runs the root command.
func Execute() error {
	root, err := newRootCommand()
	if err != nil {
		return err
	}
	return root.Execute()
}

func newRootCommand() (*cobra.Command, error) {
	cmd := &cobra.Command{
		Use:           "ironstate",
		Short:         "Declarative, Ansible-style task runner driven by main.yml",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE:          runApply,
	}

	flags := cmd.Flags()
	flags.String("playbook", "", "path to the site/main YAML document, or a directory/bare name to search for one (site.yml, main.yml, etc.); defaults to the current directory")
	flags.StringArray("vars-file", nil, "additional vars document to merge in on top of the auto-detected hostname/architecture/os_family/distribution/platform chain, before --var (repeatable; later files win on overlapping keys)")
	flags.StringArray("var", nil, "override a var by dotted key path: --var key=value (repeatable, highest precedence)")
	flags.Bool("apply", false, "actually apply changes (default: dry-run)")
	flags.StringSlice("tags", nil, "restrict processing to tasks/actions carrying any of these tags")
	flags.StringArray("tag", nil, "restrict processing to tasks/actions carrying this tag (repeatable; combines with --tags)")
	flags.String("output", "table", "result output format: table|json|ndjson (ndjson streams one JSON event per line)")
	flags.BoolP("verbose", "v", false, "verbose output")
	flags.Bool("no-color", false, "disable colored output")
	flags.Bool("allow-plugin-install", false, "allow playbook-declared plugins to be installed automatically")
	flags.Bool("allow-remote-uses", false, "pre-approve non-isolated remote 'uses:' sources instead of prompting (required for non-interactive runs)")
	addRemoteFlags(flags)
	flags.StringArray("forward-env", nil, "with --target: forward this controller environment variable to the targets (repeatable)")
	flags.Bool("ask-become-pass", false, "prompt once for the remote sudo password and send it only over the agent stdin channel")
	flags.Bool("remote-detach", false, "start remote agents in the background and collect their results later with remote logs")
	flags.Bool("disable-become", false, "internal: run without playbook become directives")
	_ = flags.MarkHidden("disable-become")

	cmd.AddCommand(newVersionCommand())
	cmd.AddCommand(newFiltersCommand())
	cmd.AddCommand(newDoctorCommand())
	cmd.AddCommand(newInitCommand())
	cmd.AddCommand(newPluginCommand())
	cmd.AddCommand(newValidateCommand())
	cmd.AddCommand(newAgentCommand())
	cmd.AddCommand(newRemoteCommand())

	return cmd, nil
}

func loadConfig(cmd *cobra.Command) (*config.Config, error) {
	cfg, err := config.Load(cmd.Flags())
	if err != nil {
		return nil, NewLoadError(err)
	}
	return cfg, nil
}

func runApply(cmd *cobra.Command, _ []string) (err error) {
	cfg, err := loadConfig(cmd)
	if err != nil {
		return err
	}
	if noColor, _ := cmd.Flags().GetBool("no-color"); noColor {
		ui.Enabled = false
	}
	if remoteRequested(cmd.Flags()) {
		return runRemoteApply(cmd, cfg)
	}
	out, err := newRunOutput(cmd, cfg.Output)
	if err != nil {
		return NewLoadError(err)
	}
	if _, isEvents := out.(*ndjsonOutput); isEvents {
		origEnabled := ui.Enabled
		ui.Enabled = false
		defer func() { ui.Enabled = origEnabled }()
	}
	defer func() { out.done(err) }()

	// Loaded from the current working directory (not the playbook's own
	// directory, and not relative to the binary) - matches how
	// config.Load's own ironstate.yaml is resolved, and how these were
	// found in the original apply.sh/ironstate.ps1 (always run from a
	// repo/project root). A missing file is not an error. Must happen
	// before anything that could reference an env var (facts, lookup('env',
	// ...), '.env'-derived vars/tags) - loaded first, deliberately.
	if _, err := packages.ImportEnvFile(".env"); err != nil {
		return NewLoadError(err)
	}
	if err := packages.RegisterEnvFileSecrets(".secrets"); err != nil {
		return NewLoadError(err)
	}

	out.start()
	defer out.stop()

	// engine.Info/Warn/Danger (and the packages/tasks Warn vars) print
	// straight to stderr; route them through the run's output so they
	// neither garble the console spinner nor escape the ndjson stream.
	origInfo, origWarn, origDanger := engine.Info, engine.Warn, engine.Danger
	origPackagesWarn, origTasksWarn := packages.Warn, tasks.Warn
	engine.Info = out.wrapLog(protocol.LevelInfo, origInfo)
	engine.Warn = out.wrapLog(protocol.LevelWarn, origWarn)
	engine.Danger = out.wrapLog(protocol.LevelDanger, origDanger)
	packages.Warn = out.wrapLog(protocol.LevelWarn, origPackagesWarn)
	tasks.Warn = out.wrapLog(protocol.LevelWarn, origTasksWarn)
	// The remote-source trust prompt both prints and reads a line - the
	// spinner must be fully paused for the whole exchange or its frames
	// overwrite the question the operator is answering.
	origConfirm := remote.Confirm
	remote.Confirm = func(kind remote.Kind, source string) (bool, error) {
		var ok bool
		var err error
		out.pause(func() { ok, err = origConfirm(kind, source) })
		return ok, err
	}
	defer func() {
		engine.Info, engine.Warn, engine.Danger = origInfo, origWarn, origDanger
		packages.Warn, tasks.Warn = origPackagesWarn, origTasksWarn
		remote.Confirm = origConfirm
	}()

	out.message("loading playbook inputs")

	resolvedFile, err := packages.ResolvePlaybookPath(cfg.Playbook)
	if err != nil {
		return NewLoadError(err)
	}

	out.message("gathering host facts")
	hostFacts := facts.Gather()
	// Not a host property, so it is set here rather than in facts.Gather.
	hostFacts["is_dry_run"] = !cfg.Apply
	out.message("loading playbook hierarchy")
	doc, err := packages.LoadHierarchy(resolvedFile, hostFacts)
	if err != nil {
		return NewLoadError(err)
	}
	docMap := model.AsMap(doc)
	repoRoot := filepath.Dir(resolvedFile)
	if inventoryVars, ok := cmd.Context().Value(inventoryVarsKey{}).(map[string]any); ok {
		docMap["vars"] = model.MergeMaps(model.Vars(docMap), inventoryVars)
	}

	// --vars-file is repeatable: each extra vars document merges in, in
	// the order given, after the auto-detected hostname/architecture/
	// os_family/distribution/platform chain (and the legacy per-username overlay) so
	// they win on overlapping keys - a later --vars-file wins over an
	// earlier one - but all before --var (the most explicit override of
	// all).
	for _, raw := range cfg.VarsFiles {
		out.message("merging vars files")
		varsFilePath := pathutil.ResolveUserPath(raw)
		overlay, err := packages.LoadFile(varsFilePath, repoRoot)
		if err != nil {
			return NewLoadError(err)
		}
		overlayMap, ok := overlay.(map[string]any)
		if !ok {
			return NewLoadError(fmt.Errorf("--vars-file %s must use the explicit 'tasks:'/'vars:' mapping form", varsFilePath))
		}
		docMap = packages.MergeDocuments(docMap, overlayMap)
	}

	out.message("preparing playbook variables")
	vars := model.Vars(docMap)
	for _, raw := range cfg.VarOverrides {
		key, value, err := model.ParseVarOverride(raw)
		if err != nil {
			return NewLoadError(err)
		}
		model.SetVarPath(vars, key, model.CoerceVarValue(value))
	}
	docMap["vars"] = vars

	engine.RegisterSecretVarPaths(vars)
	fset := filters.New()

	interpreters := cfg.FilterInterpreters
	if len(interpreters) == 0 {
		interpreters = filters.DefaultInterpreters()
	}
	filtersDir := cfg.FiltersDir
	if !filepath.IsAbs(filtersDir) {
		filtersDir = filepath.Join(repoRoot, filtersDir)
	}
	scriptPool, _, err := filters.DiscoverScriptFilters(fset, filtersDir, interpreters)
	if err != nil {
		return NewLoadError(err)
	}
	defer func() { _ = scriptPool.Close() }()

	// Resolve run-wide environment values before the soft pass so filters
	// and subprocesses see them throughout this invocation.
	envContext := map[string]any{"facts": hostFacts, "vars": vars, "envs": engine.Environment()}
	declaredEnvs, err := engine.ResolveEnvironment(model.Envs(docMap), engine.Context{Flat: envContext, Filters: fset, Apply: cfg.Apply, BaseDir: repoRoot}, handlers.All()["shell"], nil)
	if err != nil {
		return NewLoadError(err)
	}
	restoreEnvs, err := engine.SetEnvironment(declaredEnvs)
	if err != nil {
		return NewLoadError(err)
	}
	defer restoreEnvs()
	docMap["envs"] = declaredEnvs

	// Whole-document '-Soft' pass: resolves facts/vars now, leaves any
	// bare id/fact reference untouched for the per-leaf strict pass in
	// internal/engine, once that registry actually exists.
	softCtx := map[string]any{"facts": hostFacts, "vars": vars, "envs": engine.Environment()}
	// Task fields with scoped envs must wait for their own execution.
	restoreTasks := template.DeferTaskEnvs(model.AsList(docMap["tasks"]), false)
	if err := template.ResolveInPlace(docMap, softCtx, fset, "site", true); err != nil {
		restoreTasks()
		return NewLoadError(err)
	}
	restoreTasks()
	declaredPlugins, err := model.Plugins(docMap)
	if err != nil {
		return NewLoadError(err)
	}
	allowPluginInstall, err := cmd.Flags().GetBool("allow-plugin-install")
	if err != nil {
		return NewLoadError(err)
	}
	registry, pluginClients, err := loadPluginRegistry(declaredPlugins, repoRoot, allowPluginInstall, fset)
	if err != nil {
		return NewLoadError(err)
	}
	defer func() {
		for _, client := range pluginClients {
			_ = client.Close()
		}
	}()
	if len(pluginClients) > 0 {
		// The first soft pass deferred any expression that used a plugin
		// filter; resolve those now that plugin filters are registered.
		restoreTasks = template.DeferTaskEnvs(model.AsList(docMap["tasks"]), false)
		err = template.ResolveInPlace(docMap, softCtx, fset, "site", true)
		restoreTasks()
		if err != nil {
			return NewLoadError(err)
		}
	}

	out.message("expanding playbook tasks")
	taskList, err := model.TaskList(docMap)
	if err != nil {
		return NewLoadError(err)
	}

	root := repoRoot
	leaves, err := tasks.Expand(taskList, tasks.Options{
		ModuleNames:  registry.ModuleNames(),
		PackagesRoot: root,
		Facts:        hostFacts,
		Vars:         vars,
		Filters:      fset,

		AllowRemoteUses: cfg.AllowRemoteUses,
		Tags:            model.Tags(docMap),
	})
	if err != nil {
		return NewLoadError(err)
	}

	filtered := engine.FilterByTags(leaves, cfg.Tags)
	out.message("running playbook tasks")

	// The facts table waits for every 'fact'/'mount_facts' leaf to have
	// actually run (not just the fixed set gathered up front) before
	// printing, so it shows the complete, final set of facts - see
	// engine.Options.OnFactsGathered's doc comment.
	var factsErr, cancelErr error
	start := time.Now()
	disableBecome, _ := cmd.Flags().GetBool("disable-become")
	results, stopped, err := engine.Run(filtered, engine.Options{
		Handlers:        registry.Handlers(),
		Facts:           hostFacts,
		Vars:            vars,
		Filters:         fset,
		Apply:           cfg.Apply,
		Verbose:         cfg.Verbose,
		DisableBecome:   disableBecome,
		Progress:        out.step,
		OnFactsGathered: func(allFacts map[string]any) { factsErr = out.facts(allFacts) },
		OnResult:        out.result,
		Cancelled: func() error {
			cancelErr = out.cancelled()
			return cancelErr
		},
	})
	elapsed := time.Since(start)
	if err != nil && (cancelErr == nil || err != cancelErr) {
		return NewRunError(err)
	}
	if factsErr != nil {
		return NewRunError(factsErr)
	}

	out.stop()

	if err := out.finish(results, stopped, elapsed); err != nil && cancelErr == nil {
		return NewRunError(err)
	}
	if cancelErr != nil {
		return NewRunError(fmt.Errorf("run stopped: %w", cancelErr))
	}

	if stopped {
		return NewRunError(fmt.Errorf("run stopped due to a failed task"))
	}
	return nil
}

func loadPluginRegistry(declared []model.Plugin, repoRoot string, allowInstall bool, fset *filters.Registry) (*handlers.Registry, []*pluginhost.Client, error) {
	registry := handlers.NewRegistry()
	if len(declared) == 0 {
		return registry, nil, nil
	}
	store, err := pluginhost.DefaultStore()
	if err != nil {
		return nil, nil, err
	}
	lock, err := pluginhost.LoadLockFile(repoRoot)
	if err != nil {
		return nil, nil, err
	}
	clients := make([]*pluginhost.Client, 0, len(declared))
	closeClients := func() {
		for _, client := range clients {
			_ = client.Close()
		}
	}
	for _, declaredPlugin := range declared {
		version := declaredPlugin.Version
		locked, isLocked := pluginhost.LockedPlugin{}, false
		if lock != nil {
			locked, isLocked = lock.Plugins[declaredPlugin.Namespace]
			if isLocked {
				version = locked.Version
			}
		}
		manifest, err := store.ResolveVersion(declaredPlugin.Namespace, version)
		if err != nil && allowInstall {
			manifest, err = installDeclaredPlugin(store, declaredPlugin.Namespace, version)
		}
		if err != nil {
			closeClients()
			return nil, nil, fmt.Errorf("plugin %s@%s is not installed; run: ironstate plugin install %s@%s", declaredPlugin.Namespace, version, declaredPlugin.Namespace, version)
		}
		if isLocked {
			if err := pluginhost.VerifyChecksum(manifest, locked); err != nil {
				closeClients()
				return nil, nil, err
			}
		}
		binary, err := store.BinaryPath(declaredPlugin.Namespace, manifest.Version)
		if err != nil {
			closeClients()
			return nil, nil, err
		}
		client, err := pluginhost.LaunchWithCallbacks(exec.Command(binary), fset) //nolint:gosec // path comes from a validated per-user plugin manifest
		if err != nil {
			closeClients()
			return nil, nil, fmt.Errorf("launch plugin %s@%s: %w", declaredPlugin.Namespace, manifest.Version, err)
		}
		external, err := client.QualifiedHandlers(declaredPlugin.Namespace)
		if err == nil {
			err = registry.Merge(external)
		}
		if err != nil {
			_ = client.Close()
			closeClients()
			return nil, nil, err
		}
		registerPluginFilters(fset, declaredPlugin.Namespace, client)
		clients = append(clients, client)
	}
	return registry, clients, nil
}

// registerPluginFilters adds a plugin's filters under their qualified
// organization.plugin.name form, and under the bare name when no built-in,
// script, or earlier plugin filter already claims it.
func registerPluginFilters(fset *filters.Registry, namespace string, client *pluginhost.Client) {
	if fset == nil {
		return
	}
	for name, fn := range client.Filters() {
		fset.Register(namespace+"."+name, filters.Func(fn))
		if !fset.Has(name) {
			fset.Register(name, filters.Func(fn))
		}
	}
}
