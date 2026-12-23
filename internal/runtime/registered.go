package runtime

func init() {
	Register(embedded{
		name: "go-service", dir: "go-service", deployable: true, hardened: true,
		generateClients: [][]string{
			{"go", "generate", "./..."},
		},
		lock: [][]string{{"go", "mod", "tidy"}},
		specLock: [][]string{
			{"sh", "-c", "cd '" + TSClientDir + "' && npm install --package-lock-only --no-audit --no-fund"},
		},
		upgrade: [][]string{{"go", "get", "-u", "./..."}},
		files: map[string]tmpl{
			"go.mod.tmpl":           {dst: "go.mod"},
			"main.go.tmpl":          {dst: "main.go"},
			"scaffold_test.go.tmpl": {dst: "scaffold_test.go", plain: "scaffold_test_plain.go.tmpl"},
			"server.go.tmpl":        {dst: "server.go", plain: "server_plain.go.tmpl"},
			"README.md.tmpl":        {dst: "README.md"},

			"openapi.yml.tmpl": {dst: "openapi.yml", specOnly: true},
			"generate.go.tmpl": {dst: "generate.go", specOnly: true},
			// Separate the managed directive so regen preserves the author's
			// generate.go.
			"generate_clients.go.tmpl": {dst: "generate_clients.go", specOnly: true, regen: true},

			"scaffold_floor_test.go.tmpl": {dst: "scaffold_floor_test.go"},

			// In a monorepo each client needs its own package.json.
			"clients_ts_package.json.tmpl":         {dst: TSClientDir + "/package.json", specOnly: true, regen: true},
			"clients_ts_openapi_ts_config.ts.tmpl": {dst: TSClientDir + "/openapi-ts.config.ts", specOnly: true, regen: true},
			"clients_ts_tsconfig.json.tmpl":        {dst: TSClientDir + "/tsconfig.json", specOnly: true, regen: true},

			"gitignore.tmpl": {dst: ".gitignore"},
			"Makefile.tmpl":  {dst: "Makefile"},
			"dockerignore":   {dst: ".dockerignore"},

			"workflow.yaml": {dst: "", plain: "workflow_plain.yaml"},
		},
	})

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

	Register(embedded{
		name: "go-tui", dir: "go-tui", deployable: false, hardened: false, selfUpdates: true,
		lock:    [][]string{{"go", "mod", "tidy"}},
		upgrade: [][]string{{"go", "get", "-u", "./..."}},
		files: map[string]tmpl{
			"go.mod.tmpl":           {dst: "go.mod"},
			"main.go.tmpl":          {dst: "main.go"},
			"model.go.tmpl":         {dst: "model.go"},
			"go-cli/update.go.tmpl": {dst: "update.go"},
			"scaffold_test.go.tmpl": {dst: "scaffold_test.go"},
			"completion.go.tmpl":    {dst: "completion.go"},
			"VERSION.tmpl":          {dst: "VERSION"},
			"gitignore.tmpl":        {dst: ".gitignore"},
			"Makefile.tmpl":         {dst: "Makefile"},
			"README.md.tmpl":        {dst: "README.md"},
		},
	})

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
			"repack_apk.py":         {dst: "repack_apk.py", plain: "repack_apk.py"},
			"check_apk.py":          {dst: "check_apk.py", plain: "check_apk.py"},
		},
	})

	Register(embedded{
		name: "node-service", dir: "node-service", deployable: true, hardened: true,
		lock: [][]string{{"npm", "install", "--package-lock-only"}},
		files: map[string]tmpl{
			"openapi.yml.tmpl":         {dst: "openapi.yml", specOnly: true},
			"package.json.tmpl":        {dst: "package.json"},
			"tsconfig.json.tmpl":       {dst: "tsconfig.json"},
			"vite.config.ts.tmpl":      {dst: "vite.config.ts"},
			"server.ts.tmpl":           {dst: "server.ts"},
			"server.test.ts.tmpl":      {dst: "server.test.ts"},
			"gitignore":                {dst: ".gitignore"},
			"npmrc":                    {dst: ".npmrc"},
			"Makefile.tmpl":            {dst: "Makefile"},
			"README.md.tmpl":           {dst: "README.md"},
			"scripts_build-clients.sh": {dst: "scripts/build-clients.sh"},
			// Sibling clients require the repository root as the Docker
			// context. Dockerfile.dockerignore keeps exclusions local to the
			// service.
			"dockerignore": {dst: "Dockerfile.dockerignore"},
		},
	})
}
