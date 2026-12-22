package cmd

var commandAPI = Command{
	Name:    "api",
	Summary: "Make raw API requests",
	Description: "Make raw HTTP requests to Baseten management, inference, Model API, or sandbox APIs.\n\n" +
		"The HTTP method defaults to GET, or POST when --field, --raw-field, or --input is provided. " +
		"JSON responses are pretty-printed by default; non-JSON responses are streamed raw. " +
		"Use --jq to filter JSON responses. Use --verbose to write the request URL and response " +
		"headers to stderr.",
	Children: []Command{
		{
			Name:    "management",
			Summary: "Make management API requests",
			Description: "Make raw HTTP requests to the Baseten management API (api.baseten.co).\n\n" +
				"Paths are relative to /v1/, so 'baseten api management models' requests /v1/models.\n\n" +
				"For --input, regular files stream directly. Pipes are buffered up to 20 MiB " +
				"to determine the request length.",
			ArgsUsage: "<api-path>",
			ExactArgs: 1,
			Flags:     APIManagementFlags{},
			Output: &CommandOutput[JSONUndefined]{
				TextDescription: "The HTTP response body, passed through verbatim. JSON responses are " +
					"pretty-printed; non-JSON responses are streamed raw to stdout.",
				JSONDescription: "Shape depends on the requested endpoint. See the management API " +
					"OpenAPI spec at https://api.baseten.co/v1/spec.",
				Examples: []CommandExample{
					{
						Description: "GET a management resource.",
						Command:     "baseten api management models",
					},
					{
						Description: "POST a management resource with fields.",
						Command:     "baseten api management models --field name=my-model",
					},
				},
				JQExample: CommandExample{
					Description: "List model IDs from /v1/models.",
					Command:     "baseten api management models --jq '.models[].id'",
				},
			},
		},
		{
			Name:    "inference",
			Summary: "Make inference API requests",
			Description: "Make raw HTTP requests to a Baseten inference endpoint.\n\n" +
				"Requires either --model-id or --chain-id to identify the target. " +
				"Use --environment to target a specific environment (e.g. production).",
			ArgsUsage: "<api-path>",
			ExactArgs: 1,
			Flags:     APIInferenceFlags{},
			Output: &CommandOutput[JSONUndefined]{
				TextDescription: "The inference endpoint's response body, passed through verbatim. JSON " +
					"responses are pretty-printed; non-JSON responses are streamed raw.",
				JSONDescription: "Shape depends on the model and endpoint. See the inference API " +
					"OpenAPI spec at https://api.baseten.co/inference-spec.",
				Examples: []CommandExample{
					{
						Description: "POST a predict body to a model.",
						Command:     `baseten api inference production/predict --model-id <model-id> --field prompt=hello`,
					},
				},
				JQExample: CommandExample{
					Description: "Filter a JSON predict response.",
					Command:     `baseten api inference production/predict --model-id <model-id> --field prompt=hello --jq '.result'`,
				},
			},
		},
		{
			Name:    "model-api",
			Summary: "Make Model API inference requests",
			Description: "Make raw HTTP requests to the Model API inference endpoint (inference.baseten.co, or " +
				"the remote's equivalent), authenticated with the active CLI credential.\n\n" +
				"Paths are relative to the endpoint root, so 'baseten api model-api v1/models' requests " +
				"/v1/models. The model is selected by the request body, as with any OpenAI-compatible API.",
			ArgsUsage: "<api-path>",
			ExactArgs: 1,
			Flags:     APIModelAPIFlags{},
			Output: &CommandOutput[JSONUndefined]{
				TextDescription: "The Model API's response body, passed through verbatim. JSON " +
					"responses are pretty-printed; non-JSON responses (e.g. streams) are streamed raw.",
				JSONDescription: "Shape depends on the requested endpoint. See " +
					"https://docs.baseten.co/inference/model-apis/overview.",
				Examples: []CommandExample{
					{
						Description: "List the Model APIs available to the workspace.",
						Command:     "baseten api model-api v1/models",
					},
					{
						Description: "POST a chat completions request body from a file.",
						Command:     "baseten api model-api v1/chat/completions --input request.json",
					},
					{
						Description: "Enable server-side tool execution with a header and pass tools as a JSON field.",
						CommandLines: []string{
							`baseten api model-api v1/responses --header "x-baseten-server-tools:true"`,
							`--field tools='[{"type": "baseten__exa__web_search_exa"}, {"type": "baseten__exa__web_fetch_exa"}]'`,
							`--raw-field model=zai-org/GLM-5.3`,
							`--raw-field input="How's the weather in San Francisco?"`,
						},
					},
				},
				JQExample: CommandExample{
					Description: "List available model IDs.",
					Command:     "baseten api model-api v1/models --jq '.data[].id'",
				},
			},
		},
		{
			Name:    "sandbox",
			Summary: "Make sandbox API requests (PRE-RELEASE)",
			Description: sandboxPreRelease +
				"Make raw HTTP requests to a sandbox's own API, which runs processes and manages files " +
				"inside the sandbox.\n\n" +
				"Paths are relative to --sandbox-url, the sandbox's URL as shown by 'baseten sandbox describe', " +
				"so 'baseten api sandbox process --sandbox-url <url>' requests <url>/process.",
			ArgsUsage: "<api-path>",
			ExactArgs: 1,
			Flags:     APISandboxFlags{},
			Output: &CommandOutput[JSONUndefined]{
				TextDescription: "The sandbox API's response body, passed through verbatim. JSON " +
					"responses are pretty-printed; non-JSON responses are streamed raw.",
				JSONDescription: "Shape depends on the requested endpoint.",
				Examples: []CommandExample{
					{
						Description: "List processes in a sandbox, looking up its URL by name.",
						Command:     `baseten api sandbox process --sandbox-url "$(baseten sandbox describe --name my-sandbox --jq .url)"`,
					},
				},
				JQExample: CommandExample{
					Description: "List the names of the files in a sandbox's /tmp directory.",
					Command:     `baseten api sandbox filesystem/tmp --sandbox-url <url> --jq '.files[].name'`,
				},
			},
		},
	},
}

// APIFlags are shared flags for raw API commands.
type APIFlags struct {
	CommandFlags
	Method   string   `flag:"method" short:"X" desc:"HTTP method, defaults to GET or POST if fields are provided"`
	Field    []string `flag:"field" short:"F" desc:"Add a string field (key=value), parsed as JSON value"`
	RawField []string `flag:"raw-field" short:"f" desc:"Add a raw string field (key=value)"`
	Header   []string `flag:"header" short:"H" desc:"Add a request header (key:value)"`
	Input    string   `flag:"input" desc:"Read request body from file (use - for stdin)"`
}

type APIManagementFlags struct {
	APIFlags
}

type APIInferenceFlags struct {
	APIFlags
	InferenceClientFlags
}

type APIModelAPIFlags struct {
	APIFlags
}

type APISandboxFlags struct {
	APIFlags
	SandboxURL string `flag:"sandbox-url" desc:"Sandbox URL to target, as shown by 'baseten sandbox describe'" required:"true"`
}
