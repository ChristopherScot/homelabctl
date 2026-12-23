package runtime

// Register the built-in runtimes and their scaffold files.
func init() {
	Register(embedded{
		name: "go-service", dir: "go-service", deployable: true, hardened: true,
		// The go:generate directive runs oapi-gen for the server and
		// both clients. CI can regenerate them and check the diff.
		generateClients: [][]string{
			{"go", "generate", "./..."},
		},
		// Tidy the Go module and create a lockfile for the TypeScript
		// client when present. Generating the lockfile needs no local
		// node_modules.
		lock: [][]string{{"go", "mod", "tidy"}},
		specLock: [][]string{
			{"sh", "-c", "cd '" + TSClientDir + "' && npm install --package-lock-only --no-audit --no-fund"},
		},
		// Init upgrades Go dependencies before tidying the module.
		upgrade: [][]string{{"go", "get", "-u", "./..."}},
		files: map[string]tmpl{
			"go.mod.tmpl":           {dst: "go.mod"},
			"main.go.tmpl":          {dst: "main.go"},
			"scaffold_test.go.tmpl": {dst: "scaffold_test.go", plain: "scaffold_test_plain.go.tmpl"},
			"server.go.tmpl":        {dst: "server.go", plain: "server_plain.go.tmpl"},
			"README.md.tmpl":        {dst: "README.md"},

			"openapi.yml.tmpl": {dst: "openapi.yml", specOnly: true},
			"generate.go.tmpl": {dst: "generate.go", specOnly: true},
			// Keep the managed directive separate so regen preserves the
			// author's directives in generate.go.
			"generate_clients.go.tmpl": {dst: "generate_clients.go", specOnly: true, regen: true},

			"scaffold_floor_test.go.tmpl": {dst: "scaffold_floor_test.go"},

			// Publish from the client directory. A monorepo's root
			// package.json cannot describe each service's client.
			"clients_ts_package.json.tmpl":         {dst: TSClientDir + "/package.json", specOnly: true, regen: true},
			"clients_ts_openapi_ts_config.ts.tmpl": {dst: TSClientDir + "/openapi-ts.config.ts", specOnly: true, regen: true},
			"clients_ts_tsconfig.json.tmpl":        {dst: TSClientDir + "/tsconfig.json", specOnly: true, regen: true},

			"gitignore.tmpl": {dst: ".gitignore"},
			"Makefile.tmpl":  {dst: "Makefile"},
			"dockerignore":   {dst: ".dockerignore"},

			// Init chooses the workflow path. Register it here to select
			// the variant that omits spec generation.
			"workflow.yaml": {dst: "", plain: "workflow_plain.yaml"},
		},
	})

	// The CLI publishes release archives and can update its own binary.
	Register(embedded{
		name: "go-cli", dir: "go-cli", deployable: false, hardened: false, selfUpdates: true,
		lock:    [][]string{{"go", "mod", "tidy"}},
		upgrade: [][]string{{"go", "get", "-u", "./..."}},
		files: map[string]tmpl{
			"go.mod.tmpl":           {dst: "go.mod"},
			"main.go.tmpl":          {dst: "main.go"},
			"update.go.tmpl":        {dst: "update.go"},
			"scaffold_test.go.tmpl": {dst: "scaffold_test.go"},
			"completion.go.tmpl":    {dst: "completion.go"},
			"VERSION.tmpl":          {dst: "VERSION"},
			"gitignore.tmpl":        {dst: ".gitignore"},
			"Makefile.tmpl":         {dst: "Makefile"},
			"README.md.tmpl":        {dst: "README.md"},
		},
	})

	// The TUI runs a Bubble Tea program from its root command. It uses the
	// CLI release layout.
	Register(embedded{
		name: "go-tui", dir: "go-tui", deployable: false, hardened: false, selfUpdates: true,
		lock:    [][]string{{"go", "mod", "tidy"}},
		upgrade: [][]string{{"go", "get", "-u", "./..."}},
		files: map[string]tmpl{
			"go.mod.tmpl":   {dst: "go.mod"},
			"main.go.tmpl":  {dst: "main.go"},
			"model.go.tmpl": {dst: "model.go"},
			// Share the CLI updater so both tools receive the same
			// fixes.
			"go-cli/update.go.tmpl": {dst: "update.go"},
			"scaffold_test.go.tmpl": {dst: "scaffold_test.go"},
			"completion.go.tmpl":    {dst: "completion.go"},
			"VERSION.tmpl":          {dst: "VERSION"},
			"gitignore.tmpl":        {dst: ".gitignore"},
			"Makefile.tmpl":         {dst: "Makefile"},
			"README.md.tmpl":        {dst: "README.md"},
		},
	})

	// The Gio project runs on the desktop during development and ships an
	// Android APK.
	Register(embedded{
		name: "go-mobile", dir: "go-mobile", deployable: false, hardened: false,
		lock:    [][]string{{"go", "mod", "tidy"}},
		upgrade: [][]string{{"go", "get", "-u", "./..."}},
		files: map[string]tmpl{
			"go.mod.tmpl":           {dst: "go.mod"},
			"main.go.tmpl":          {dst: "main.go"},
			"state.go.tmpl":         {dst: "state.go"},
			"scaffold_test.go.tmpl": {dst: "scaffold_test.go"},
			"VERSION.tmpl":          {dst: "VERSION"},
			"gitignore.tmpl":        {dst: ".gitignore"},
			"Makefile.tmpl":         {dst: "Makefile"},
			"README.md.tmpl":        {dst: "README.md"},
			// Copy the APK packaging and verification scripts unchanged.
			"repack_apk.py": {dst: "repack_apk.py", plain: "repack_apk.py"},
			"check_apk.py":  {dst: "check_apk.py", plain: "check_apk.py"},
		},
	})

	Register(embedded{
		name: "node-service", dir: "node-service", deployable: true, hardened: true,
		// The Docker build runs npm ci and needs package-lock.json.
		lock: [][]string{{"npm", "install", "--package-lock-only"}},
		files: map[string]tmpl{
			"openapi.yml.tmpl":    {dst: "openapi.yml", specOnly: true},
			"package.json.tmpl":   {dst: "package.json"},
			"tsconfig.json.tmpl":  {dst: "tsconfig.json"},
			"vite.config.ts.tmpl": {dst: "vite.config.ts"},
			"server.ts.tmpl":      {dst: "server.ts"},
			"server.test.ts.tmpl": {dst: "server.test.ts"},
			"gitignore":           {dst: ".gitignore"},
			// The npmrc enables engine-strict to catch an incompatible
			// Node version during installation.
			"npmrc":                    {dst: ".npmrc"},
			"Makefile.tmpl":            {dst: "Makefile"},
			"README.md.tmpl":           {dst: "README.md"},
			"scripts_build-clients.sh": {dst: "scripts/build-clients.sh"},
			// Node builds use the repository root as context to include
			// sibling clients. Dockerfile.dockerignore keeps the
			// exclusions beside the service Dockerfile in a monorepo.
			"dockerignore": {dst: "Dockerfile.dockerignore"},
		},
	})
}
