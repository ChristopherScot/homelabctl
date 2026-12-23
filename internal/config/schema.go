package config

// Schema is the JSON Schema for config.yaml.
//
// Generated files reference it with a `# yaml-language-server: $schema=`
// line, matching the convention already used by the arr-stack values
// files, so editors offer completion and flag unknown keys as you type.
// Load rejects an unrecognised key outright, so this is not the only
// guard against `hardend: false` - but it is the one that catches it in
// the editor, before a commit rather than at deploy time.
//
// Hand-maintained alongside the Config struct rather than reflected at
// runtime. Reflection could produce the property names, but not the
// descriptions, minimums, patterns and enums that make the completions
// worth having - carrying those in struct tags would mean inventing a
// dialect to hold prose. TestSchemaCoversConfig fails if a yaml-tagged
// field is missing here, which is the cheap half of the guarantee.
const Schema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "homelab service",
  "type": "object",
  "required": ["name", "team", "runtime"],
  "additionalProperties": false,
  "properties": {
    "name": {
      "type": "string",
      "pattern": "^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$",
      "description": "DNS label: lowercase letters, digits and hyphens, starting with a letter."
    },
    "team": { "type": "string", "description": "Owning team; becomes a label on every resource." },
    "runtime": {
      "type": "string",
      "description": "Which language/shape plugin builds this. See homelabctl init --help.",
      "examples": ["go-service", "node-service", "go-cli", "go-tui"]
    },
    "module": {
      "type": "string",
      "description": "Go module path. Derived from the repo (and the service directory, in a monorepo) unless set here - needed when the repo is not named after the service. Go requires this to match where the module is fetched from.",
      "examples": ["github.com/owner/go-widget"]
    },
    "kind": {
      "type": "string",
      "enum": ["service", "cronjob"],
      "default": "service",
      "description": "What Kubernetes shape this becomes. A service is long-running; a cronjob runs on a schedule and gets no Service, probes or ingress."
    },
    "schedule": {
      "type": "string",
      "description": "Cron expression. Required for kind: cronjob."
    },
    "timeZone": {
      "type": "string",
      "default": "UTC",
      "description": "Zone the schedule is read in. Without it Kubernetes uses UTC, so a schedule reading 3am fires at 11pm ET the evening before.",
      "examples": ["America/New_York"]
    },
    "namespace": { "type": "string", "description": "Defaults to the service name." },
    "replicas": { "type": "integer", "minimum": 1, "default": 1, "description": "Pods to run. With scaleToZero, the most it wakes up to: it runs none while idle." },
    "port": { "type": "integer", "minimum": 1, "maximum": 65535, "default": 3000 },
    "hardened": {
      "type": "boolean",
      "default": true,
      "description": "Run non-root with a read-only root filesystem. Leave on unless the image cannot."
    },
    "metrics": {
      "type": "boolean",
      "default": true,
      "description": "Annotate the pod for Prometheus scraping. The service must serve /metrics."
    },
    "spec": {
      "type": "boolean",
      "default": true,
      "description": "Create openapi.yml if missing during init or regen. Go services also generate a server interface and clients. Set false to skip the spec."
    },
    "image": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "repository": { "type": "string", "description": "Registry path without a tag, lowercase. Any registry works; ghcr.io is the default because the generated workflow authenticates to it with GITHUB_TOKEN. Another registry means editing that workflow's login step." }
      }
    },
    "env": {
      "type": "object",
      "description": "Environment variables. A literal value, or a reference to a key in a Kubernetes Secret another tool created - an operator-minted database credential, say. Secrets kept in Vault belong under 'secrets' instead. Bulk injection of a whole secret is deliberately not offered: it would deliver the operator's key names rather than the ones this service reads, and this tool could not know what they are.",
      "additionalProperties": {
        "oneOf": [
          { "type": "string" },
          {
            "type": "object",
            "required": ["secretKeyRef"],
            "additionalProperties": false,
            "properties": {
              "secretKeyRef": {
                "type": "object",
                "required": ["name", "key"],
                "additionalProperties": false,
                "description": "One key in one Kubernetes Secret, the same shape as the Kubernetes field of this name.",
                "properties": {
                  "name": { "type": "string", "description": "The Secret's name, in this namespace." },
                  "key": { "type": "string", "description": "Which key of it to read. CNPG writes a connection string under 'uri'." }
                }
              }
            }
          }
        ]
      }
    },
    "minVersion": {
      "type": "string",
      "pattern": "^v[0-9]+\\.[0-9]+\\.[0-9]+$",
      "description": "Oldest client version this service still answers. A client reporting a Client-Version below this gets 410 Gone. Written with the leading v, as v0.3.0. Hand-set and expected to trail real releases by a long way - it means 'older than this is actively harmful', not 'the current version'. Defaults to v0.0.1, which every real version clears, so the check is inert until raised."
    },
    "secrets": {
      "type": "object",
      "required": ["vaultPath", "keys"],
      "additionalProperties": false,
      "description": "Generates a SecretStore and ExternalSecret bound to this service's own Vault path.",
      "properties": {
        "vaultPath": { "type": "string", "description": "Path under kv, e.g. myservice/config." },
        "keys": {
          "type": "array",
          "minItems": 1,
          "description": "Environment variables to inject. NAME reads the property 'name'; NAME: prop reads 'prop' under this service's vaultPath; NAME: other/path/prop reads from another path, for a credential that belongs to something else and is reused rather than reissued.",
          "items": {
            "oneOf": [
              { "type": "string" },
              {
                "type": "object",
                "minProperties": 1,
                "maxProperties": 1,
                "additionalProperties": { "type": "string" }
              }
            ]
          }
        }
      }
    },
    "ingress": {
      "type": "object",
      "required": ["hosts"],
      "additionalProperties": false,
      "properties": {
        "hosts": {
          "type": "array",
          "minItems": 1,
          "uniqueItems": true,
          "description": "Hostnames this service answers on. A bare name derives TLS from the name itself: a single label or a private suffix (.lab, .local, .internal) cannot be certified by a public CA. Use a name/tls mapping only when that derivation is wrong.",
          "items": {
            "oneOf": [
              { "type": "string" },
              {
                "type": "object",
                "required": ["name"],
                "additionalProperties": false,
                "properties": {
                  "name": { "type": "string" },
                  "tls": { "type": "boolean" },
                  "public": { "type": "boolean", "description": "Route THIS host via the internet-facing controller. Omit to follow ingress.public. Per host, so a service can hold a LAN name and a public one without dragging one onto the other's controller." },
                  "rateLimitRPS": { "type": "integer", "minimum": 1, "description": "Requests per second allowed from ONE CLIENT IP on this host. Per IP, not per user and not a total, and per controller replica. Covers every path on the host: nginx cannot vary a limit by path." }
                }
              }
            ]
          }
        },
        "public": { "type": "boolean", "description": "Default for every host that does not set its own. A host-level public wins; prefer it when only some names are internet-facing." },
        "authelia": { "type": "boolean", "description": "Put Authelia forward-auth in front. LAN-only: it cannot cover a host that is public, because the auth host resolves on the LAN only." },
        "path": { "type": "string", "pattern": "^/", "description": "URL prefix this service answers on, default /. Lets several services share one hostname; the prefix is stripped before the request reaches the service." }
      }
    },
    "scaleToZero": {
      "type": "object",
      "additionalProperties": false,
      "description": "Sleep when idle and wake on the next request, through the cluster's KEDA HTTP add-on. Needs an ingress, and replicas becomes the most it wakes up to. Woken traffic arrives from the keda namespace rather than from nginx, so a NetworkPolicy among manifests that selects this service must admit the keda namespace; render refuses one that does not. The objects it adds, in scale-to-zero.yaml, take no patches or override, nor does kustomization.yaml, and render refuses a patch or override elsewhere that pins replicas or routes the Ingress past the interceptor.",
      "properties": {
        "idleSeconds": { "type": "integer", "minimum": 1, "default": 900, "description": "Seconds without a request before the service scales back to zero." },
        "wakingPage": { "type": "string", "description": "UTF-8 HTML file in the service directory, served with a Refresh header while the service wakes. Without one, the first request is held until the service is ready." }
      }
    },
    "probes": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "path": { "type": "string", "default": "/healthz", "description": "Path the LIVENESS probe hits, and the readiness probe too unless readyPath overrides it. Liveness asks whether to restart this pod." },
        "readyPath": { "type": "string", "description": "Path the READINESS probe hits, when it differs from path. Readiness asks whether to send this pod traffic - a service with a database can be alive and unable to serve. Omit to use path, which is what a service with only one health endpoint wants." }
      }
    },
    "resources": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "cpuRequest": { "type": "string", "default": "10m" },
        "memoryRequest": { "type": "string", "default": "32Mi" },
        "memoryLimit": { "type": "string", "default": "64Mi" }
      }
    },
    "patches": {
      "type": "object",
      "additionalProperties": { "type": "string" },
      "description": "Adjust generated manifests without owning them. Keyed by resource kind (Deployment, Service, CronJob, Ingress, Namespace); each value is a YAML fragment merged into that resource. Supply only what differs so later convention changes still apply.",
      "examples": [{ "Deployment": "spec:\n  template:\n    metadata:\n      annotations:\n        example.com/team: platform\n" }]
    },
    "overrides": {
      "type": "object",
      "additionalProperties": { "type": "string" },
      "description": "Replace a generated file wholesale. This opts the service OUT of future convention changes for that file - prefer patches. {{ .ImageURL }} is substituted."
    },
    "manifests": {
      "type": "array",
      "items": { "type": "string" },
      "description": "Hand-written Kubernetes manifests this service owns, relative to the service directory, copied into the render output and listed in kustomization.yaml. For shapes this tool does not generate: a CNPG Cluster, a PVC, a NetworkPolicy. Argo applies them with prune enabled, so annotate anything holding data with argocd.argoproj.io/sync-options: Prune=false.",
      "examples": [["db.yaml"]]
    }
  }
}
`
