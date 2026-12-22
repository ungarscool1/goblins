package helm

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const workloadsNamespace = "goblins-workloads"

// examples returns the values files docs/kubernetes.md shows for each provider, so what it tells
// an operator to write is what is tested. They start with "# values: <name>".
func examples(t *testing.T) map[string]string {
	t.Helper()
	doc, err := os.ReadFile("../../docs/kubernetes.md")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, block := range strings.Split(string(doc), "```yaml\n# values: ")[1:] {
		name, rest, _ := strings.Cut(block, "\n")
		body, _, _ := strings.Cut(rest, "\n```")
		out[name] = body
	}
	return out
}

func valuesFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func renderValues(t *testing.T, body string, args ...string) []object {
	t.Helper()
	return render(t, append([]string{"-f", valuesFile(t, body)}, args...)...)
}

// refused renders values that must not render, and returns what Helm says.
func refused(t *testing.T, body string) string {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is not installed")
	}
	out, err := exec.Command("helm", "template", "g", "../../deploy/helm/goblins",
		"--namespace", "goblins", "-f", valuesFile(t, body)).CombinedOutput()
	if err == nil {
		t.Fatalf("rendered:\n%s", body)
	}
	return string(out)
}

func find(t *testing.T, objs []object, kind, name string) object {
	t.Helper()
	for _, o := range objs {
		if o.Kind == kind && o.Metadata["name"] == name {
			return o
		}
	}
	t.Fatalf("no %s %s", kind, name)
	return object{}
}

type keyRef struct {
	Name string `yaml:"name"`
	Key  string `yaml:"key"`
}

// podSpec is what these tests read of a pod.
type podSpec struct {
	ImagePullSecrets []keyRef `yaml:"imagePullSecrets"`
	Containers       []struct {
		Env []struct {
			Name      string `yaml:"name"`
			Value     string `yaml:"value"`
			ValueFrom struct {
				SecretKeyRef keyRef `yaml:"secretKeyRef"`
			} `yaml:"valueFrom"`
		} `yaml:"env"`
		EnvFrom []struct {
			SecretRef keyRef `yaml:"secretRef"`
		} `yaml:"envFrom"`
		VolumeMounts []struct {
			Name      string `yaml:"name"`
			MountPath string `yaml:"mountPath"`
		} `yaml:"volumeMounts"`
	} `yaml:"containers"`
	Volumes []struct {
		Name   string `yaml:"name"`
		Secret struct {
			SecretName string `yaml:"secretName"`
			Items      []struct {
				Key  string `yaml:"key"`
				Path string `yaml:"path"`
			} `yaml:"items"`
		} `yaml:"secret"`
		CSI struct {
			Driver string `yaml:"driver"`
		} `yaml:"csi"`
	} `yaml:"volumes"`
}

// podOf returns the pod of a Deployment or StatefulSet, and its annotations.
func podOf(t *testing.T, o object) (podSpec, map[string]string) {
	t.Helper()
	var w struct {
		Spec struct {
			Template struct {
				Metadata struct {
					Annotations map[string]string `yaml:"annotations"`
				} `yaml:"metadata"`
				Spec podSpec `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal([]byte(o.Raw), &w); err != nil {
		t.Fatal(err)
	}
	return w.Spec.Template.Spec, w.Spec.Template.Metadata.Annotations
}

// env returns the Secrets taken whole, in order, and the variable each single key fills.
func (p podSpec) env() (whole []string, keys map[string]keyRef) {
	keys = map[string]keyRef{}
	for _, from := range p.Containers[0].EnvFrom {
		whole = append(whole, from.SecretRef.Name)
	}
	for _, e := range p.Containers[0].Env {
		if e.ValueFrom.SecretKeyRef.Name != "" {
			keys[e.Name] = e.ValueFrom.SecretKeyRef
		}
	}
	return whole, keys
}

func (p podSpec) mounts() map[string]string {
	out := map[string]string{}
	for _, m := range p.Containers[0].VolumeMounts {
		out[m.Name] = m.MountPath
	}
	return out
}

func TestSecretsFromSeveralSourcesWithKeysRenamed(t *testing.T) {
	objs := renderValues(t, `
existingSecret: first
secretFiles: {jira: jira-token}
secrets:
  env: [second, third]
  envKeys:
    GOBLINS_WEBHOOK_SECRET: {name: app, key: webhook-secret}
    JIRA_TOKEN: {name: jira, key: token}
  files:
    github-app: {name: app, items: {private-key: key.pem}}
    whole: {name: other}
`)
	pod, _ := podOf(t, find(t, objs, "Deployment", "g"))
	whole, keys := pod.env()
	if !slices.Equal(whole, []string{"first", "second", "third"}) {
		t.Errorf("whole Secrets = %v", whole)
	}
	if keys["GOBLINS_WEBHOOK_SECRET"] != (keyRef{"app", "webhook-secret"}) ||
		keys["JIRA_TOKEN"] != (keyRef{"jira", "token"}) {
		t.Errorf("single keys = %v", keys)
	}
	mounts := pod.mounts()
	files := map[string]string{}
	for _, v := range pod.Volumes {
		if v.Secret.SecretName == "" {
			continue
		}
		files[mounts[v.Name]] = v.Secret.SecretName
		for _, i := range v.Secret.Items {
			files[mounts[v.Name]+"/"+i.Path] = v.Secret.SecretName + ":" + i.Key
		}
	}
	for path, want := range map[string]string{"/run/secrets/jira": "jira-token",
		"/run/secrets/github-app/key.pem": "app:private-key", "/run/secrets/whole": "other"} {
		if files[path] != want {
			t.Errorf("%s comes from %q, want %q", path, files[path], want)
		}
	}
}

// The fields used before secrets existed keep rendering what they did.
func TestOlderSecretValuesStillRender(t *testing.T) {
	pod, annotations := podOf(t, find(t, renderValues(t, `
existingSecret: goblins-env
secretFiles: {github-app: my-app}
storage: {driver: postgres, postgres: {dsnSecret: {name: db, key: url}}}
`), "Deployment", "g"))
	whole, keys := pod.env()
	if !slices.Equal(whole, []string{"goblins-env"}) || len(keys) != 1 ||
		keys["GOBLINS_POSTGRES_DSN"] != (keyRef{"db", "url"}) {
		t.Errorf("environment = %v, %v", whole, keys)
	}
	if pod.mounts()["secret-github-app"] != "/run/secrets/github-app" {
		t.Errorf("mounts = %v", pod.mounts())
	}
	if len(annotations) != 1 || annotations["checksum/config"] == "" ||
		len(pod.ImagePullSecrets) != 0 {
		t.Errorf("annotations = %v, pull secrets = %v", annotations, pod.ImagePullSecrets)
	}
}

// Every documented example renders its provider's objects in the release namespace, with no
// cluster and no CRD, and reaches the control plane.
func TestDocumentedProviderExamplesRender(t *testing.T) {
	all := examples(t)
	for name, kinds := range map[string][]string{"plain Secrets": nil,
		"External Secrets Operator": {"SecretStore", "ExternalSecret"},
		"Vault Secrets Operator":    {"VaultConnection", "VaultAuth", "VaultStaticSecret"},
		"Sealed Secrets":            {"SealedSecret"},
		"Secrets Store CSI driver":  {"SecretProviderClass"},
		"Vault Agent injector":      nil, "bundled PostgreSQL": nil} {
		t.Run(name, func(t *testing.T) {
			if all[name] == "" {
				t.Fatal("not in docs/kubernetes.md")
			}
			got := map[string]bool{}
			for _, o := range renderValues(t, all[name]) {
				got[o.Kind] = true
				if o.Kind == "Secret" || strings.Contains(o.Raw, "{{ include") {
					t.Errorf("rendered:\n%s", o.Raw)
				}
				if ns := o.Metadata["namespace"]; slices.Contains(kinds, o.Kind) && ns != nil &&
					ns != "goblins" {
					t.Errorf("%s is in %v", o.Kind, ns)
				}
			}
			for _, k := range kinds {
				if !got[k] {
					t.Errorf("no %s in %v", k, got)
				}
			}
		})
	}
	if len(all) != 7 {
		t.Errorf("%d examples are documented, some of them untested", len(all))
	}
}

func TestOperatorExamplesFillTheControlPlane(t *testing.T) {
	for name, maker := range map[string]string{"External Secrets Operator": "ExternalSecret",
		"Vault Secrets Operator": "VaultStaticSecret"} {
		objs := renderValues(t, examples(t)[name])
		find(t, objs, maker, "goblins-github-app")
		find(t, objs, maker, "goblins-agent")
		dep := find(t, objs, "Deployment", "g")
		pod, _ := podOf(t, dep)
		whole, keys := pod.env()
		if !slices.Equal(whole, []string{"goblins-agent"}) ||
			keys["GOBLINS_WEBHOOK_SECRET"].Name != "goblins-github-app" ||
			pod.mounts()["secret-github-app"] != "/run/secrets/github-app" {
			t.Errorf("%s: %v, %v, %v", name, whole, keys, pod.mounts())
		}
		restarts := strings.Contains(dep.Raw, "reloader.stakater.com/auto")
		for _, o := range objs {
			restarts = restarts || o.Kind == maker && strings.Contains(o.Raw, "kind: Deployment")
		}
		if !restarts {
			t.Errorf("%s: nothing restarts the control plane on a new value", name)
		}
	}
}

func TestFileProvidersReachTheControlPlane(t *testing.T) {
	all := examples(t)
	pod, _ := podOf(t, find(t, renderValues(t, all["Secrets Store CSI driver"]), "Deployment", "g"))
	driver := ""
	for _, v := range pod.Volumes {
		if v.Name == "vault" {
			driver = v.CSI.Driver
		}
	}
	if driver != "secrets-store.csi.k8s.io" || pod.mounts()["vault"] != "/run/secrets/vault" {
		t.Errorf("driver = %q, mounts = %v", driver, pod.mounts())
	}
	_, notes := podOf(t, find(t, renderValues(t, all["Vault Agent injector"]), "Deployment", "g"))
	tmpl := notes["vault.hashicorp.com/agent-inject-template-webhook-secret"]
	if notes["vault.hashicorp.com/agent-inject"] != "true" || notes["checksum/config"] == "" ||
		!strings.Contains(tmpl, `{{- with secret "kv/data/goblins/github-app" -}}`) {
		t.Errorf("annotations = %v", notes)
	}
}

// everySecretValue sets each value that carries a secret, or a way to one, with "marked" in it.
const everySecretValue = `
existingSecret: marked-a
secretFiles: {marked-b: marked-b}
secrets:
  env: [marked-c]
  envKeys: {MARKED: {name: marked-d, key: k}}
  files: {marked-e: {name: marked-e}}
serviceAccount: {annotations: {marked/identity: x}}
podAnnotations: {marked/pod: x}
deploymentAnnotations: {marked/deployment: x}
extraVolumes: [{name: marked-f, csi: {driver: marked}}]
extraVolumeMounts: [{name: marked-f, mountPath: /marked}]
imagePullSecrets: [{name: marked-g}]
extraObjects: [{apiVersion: v1, kind: Marked, metadata: {name: marked, namespace: goblins}}]
storage: {driver: postgres}
postgresql: {enabled: true, auth: {existingSecret: marked-h}}
workloads: {imagePullSecrets: [{name: workloads-registry}]}
agentLogin: {enabled: true}
egressProxy: {enabled: true}
`

// Workloads, where a change's code runs, see nothing of the control plane's secrets. The
// runtime's own pods are checked in internal/runtime/kubernetes.
func TestWorkloadsGetNoneOfTheSecrets(t *testing.T) {
	seen := map[string]bool{}
	for _, o := range renderValues(t, everySecretValue) {
		if o.Metadata["namespace"] != workloadsNamespace {
			seen["control plane"] = seen["control plane"] || strings.Contains(o.Raw, "marked")
			continue
		}
		seen[o.Kind] = true
		if strings.Contains(strings.ToLower(o.Raw), "marked") {
			t.Errorf("%s %v refers to the control plane's secrets:\n%s", o.Kind,
				o.Metadata["name"], o.Raw)
		}
		if o.Kind != "ServiceAccount" && strings.Contains(o.Raw, "workloads-registry") {
			t.Errorf("%s names the pull secret, not only the service account", o.Kind)
		}
	}
	for _, k := range []string{"control plane", "Deployment", "Pod", "ServiceAccount"} {
		if !seen[k] {
			t.Errorf("%s was not checked", k)
		}
	}
}

// The control plane may create and delete workload Secrets, and read none, anywhere.
func TestControlPlaneCannotReadSecrets(t *testing.T) {
	for _, o := range renderValues(t, everySecretValue) {
		for _, r := range o.Rules {
			for _, verb := range []string{"get", "list", "watch", "*"} {
				if slices.Contains(r.Resources, "secrets") && slices.Contains(r.Verbs, verb) {
					t.Errorf("%s %v may %s Secrets", o.Kind, o.Metadata["name"], verb)
				}
			}
		}
	}
}

func TestBundledPostgresUsesTheProvidedSecret(t *testing.T) {
	values := examples(t)["bundled PostgreSQL"]
	objs := renderValues(t, values)
	want := keyRef{"goblins-db", "password"}
	db, _ := podOf(t, find(t, objs, "StatefulSet", "g-postgresql"))
	if _, keys := db.env(); keys["POSTGRES_PASSWORD"] != want {
		t.Errorf("database: %v", keys)
	}
	pod, _ := podOf(t, find(t, objs, "Deployment", "g"))
	if _, keys := pod.env(); keys["PGPASSWORD"] != want {
		t.Errorf("control plane: %v", keys)
	}
	again := renderValues(t, values)
	for i := range objs {
		if objs[i].Raw != again[i].Raw {
			t.Errorf("two renders differ:\n%s\n%s", objs[i].Raw, again[i].Raw)
		}
	}
}

func TestChartRefusesUnsafeSecrets(t *testing.T) {
	for body, want := range map[string]string{
		"storage: {driver: postgres}\npostgresql: {enabled: true}":                "auth.existingSecret",
		"extraObjects: [{apiVersion: v1, kind: Secret, stringData: {a: hunter}}]": "Helm release",
		"extraObjects: [{apiVersion: v1}]":                                        "kind",
		"secrets: {envKeys: {GOBLINS_LISTEN: {name: a, key: b}}}":                 "sets this",
		"secrets: {envKeys: {TOKEN: {name: a}}}":                                  "key is required",
		"secrets: {files: {a: {items: {b: c}}}}":                                  "name is required",
		"secrets: {files: {a: {name: b}}}\nsecretFiles: {a: c}":                   "keep one",
	} {
		if out := refused(t, body); !strings.Contains(out, want) || strings.Contains(out, "hunter") {
			t.Errorf("%s\nsaid: %s", body, out)
		}
	}
}
