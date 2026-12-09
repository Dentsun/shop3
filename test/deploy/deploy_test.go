// Package deploy_test checks the Kustomize base in deploy/k8s/shop3 without a cluster: the files are read directly, so
// `make test` needs no kubectl (`make deploy-check` also renders them with it). The contract the base keeps is
// deploy/k8s/shop3/README.md and ADR 0041.
package deploy_test

import (
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/Dentsun/shop3/internal/config"
)

const (
	baseDir   = "../../deploy/k8s/shop3"
	shopUID   = 10001
	shopPort  = 8082
	secretRef = "shop3-app"
)

// The Secret keys the base references and never defines.
var secretKeys = []string{"SHOP3_DATABASE_URL", "SHOP3_API_KEYS", "SHOP3_ADMIN_KEY", "SHOP3_PAGE_KEY", "SHOP3_ACQUIRER_API_KEY"}

// The Secret keys the base references as optional: with the RPC URL absent the NFT purchase route is off.
var chainSecretKeys = []string{"SHOP3_CHAIN_RPC_URL", "SHOP3_WALLET_KEY"}

// The ConfigMap's placeholder URLs: the hosted check must refuse each one until an overlay sets it.
var placeholderURLs = []string{"SHOP3_PUBLIC_URL", "SHOP3_ACQUIRER_URL", "SHOP3_ACQUIRER_BROWSER_URL"}

// The ConfigMap's placeholder chain addresses, refused the same way.
var placeholderAddresses = []string{"SHOP3_TOKEN_ADDRESS", "SHOP3_WALLET_ADDRESS", "SHOP3_NFT_ADDRESS"}

// shutdownBudgetSeconds is the sum of the shutdown waits in cmd/shop3/main.go (request drain, reconcilers, telemetry),
// read from the source so the grace period cannot drift from them (ADR 0047).
func shutdownBudgetSeconds(t *testing.T) int {
	t.Helper()
	src, err := os.ReadFile("../../cmd/shop3/main.go")
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, name := range []string{"shutdownTimeout", "reconcilerShutdownWait", "telemetryShutdownTimeout"} {
		m := regexp.MustCompile(`(?m)^\s*` + name + `\s*=\s*(\d+) \* time\.Second`).FindSubmatch(src)
		if m == nil {
			t.Fatalf("cmd/shop3/main.go has no `%s = N * time.Second` constant", name)
		}
		n, _ := strconv.Atoi(string(m[1]))
		total += n
	}
	return total
}

// anvilKey is Anvil's published account 3 key, the shop wallet of the local stack; it must never reach the base.
const anvilKey = "0x7c852118294e51e653712a81e05800f419141751be58f605c371e15141b007a6" //nolint:gosec // published in Foundry's docs

type kustomization struct {
	Namespace string   `yaml:"namespace"`
	Resources []string `yaml:"resources"`
}

type probe struct {
	HTTPGet *struct {
		Path string `yaml:"path"`
		Port int    `yaml:"port"`
	} `yaml:"httpGet"`
}

type container struct {
	Name            string `yaml:"name"`
	Image           string `yaml:"image"`
	ImagePullPolicy string `yaml:"imagePullPolicy"`
	EnvFrom         []struct {
		ConfigMapRef struct {
			Name string `yaml:"name"`
		} `yaml:"configMapRef"`
	} `yaml:"envFrom"`
	Env []struct {
		Name      string `yaml:"name"`
		Value     string `yaml:"value"`
		ValueFrom struct {
			SecretKeyRef struct {
				Name     string `yaml:"name"`
				Key      string `yaml:"key"`
				Optional bool   `yaml:"optional"`
			} `yaml:"secretKeyRef"`
		} `yaml:"valueFrom"`
	} `yaml:"env"`
	SecurityContext struct {
		AllowPrivilegeEscalation *bool `yaml:"allowPrivilegeEscalation"`
		ReadOnlyRootFilesystem   *bool `yaml:"readOnlyRootFilesystem"`
		RunAsNonRoot             *bool `yaml:"runAsNonRoot"`
		RunAsUser                int   `yaml:"runAsUser"`
		Capabilities             struct {
			Drop []string `yaml:"drop"`
			Add  []string `yaml:"add"`
		} `yaml:"capabilities"`
	} `yaml:"securityContext"`
	Ports []struct {
		ContainerPort int `yaml:"containerPort"`
	} `yaml:"ports"`
	LivenessProbe  probe `yaml:"livenessProbe"`
	ReadinessProbe probe `yaml:"readinessProbe"`
	Resources      struct {
		Requests map[string]string `yaml:"requests"`
		Limits   map[string]string `yaml:"limits"`
	} `yaml:"resources"`
}

type deployment struct {
	Spec struct {
		Replicas int `yaml:"replicas"`
		Selector struct {
			MatchLabels map[string]string `yaml:"matchLabels"`
		} `yaml:"selector"`
		Template struct {
			Metadata struct {
				Labels map[string]string `yaml:"labels"`
			} `yaml:"metadata"`
			Spec struct {
				TerminationGracePeriodSeconds int   `yaml:"terminationGracePeriodSeconds"`
				EnableServiceLinks            *bool `yaml:"enableServiceLinks"`
				SecurityContext               struct {
					RunAsNonRoot *bool `yaml:"runAsNonRoot"`
					RunAsUser    int   `yaml:"runAsUser"`
				} `yaml:"securityContext"`
				Containers []container `yaml:"containers"`
			} `yaml:"spec"`
		} `yaml:"template"`
	} `yaml:"spec"`
}

type service struct {
	Spec struct {
		Selector map[string]string `yaml:"selector"`
		Ports    []struct {
			Port int `yaml:"port"`
		} `yaml:"ports"`
	} `yaml:"spec"`
}

type configMap struct {
	Data map[string]string `yaml:"data"`
}

// base is every document of the base, by kind, plus the raw text of its files.
type base struct {
	kust       kustomization
	kinds      []string
	deployment deployment
	service    service
	configMap  configMap
	text       string
}

func loadBase(t *testing.T) base {
	t.Helper()
	var b base
	read := func(name string) []byte {
		raw, err := os.ReadFile(filepath.Join(baseDir, name)) //nolint:gosec // fixed names under the repo
		if err != nil {
			t.Fatal(err)
		}
		b.text += string(raw)
		return raw
	}
	if err := yaml.Unmarshal(read("kustomization.yaml"), &b.kust); err != nil {
		t.Fatal(err)
	}
	for _, name := range b.kust.Resources {
		dec := yaml.NewDecoder(strings.NewReader(string(read(name))))
		for {
			var node yaml.Node
			if err := dec.Decode(&node); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			var head struct {
				Kind string `yaml:"kind"`
			}
			var err error
			if err = node.Decode(&head); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			b.kinds = append(b.kinds, head.Kind)
			switch head.Kind {
			case "Deployment":
				err = node.Decode(&b.deployment)
			case "Service":
				err = node.Decode(&b.service)
			case "ConfigMap":
				err = node.Decode(&b.configMap)
			}
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
	return b
}

func (b base) shop(t *testing.T) container {
	t.Helper()
	cs := b.deployment.Spec.Template.Spec.Containers
	if len(cs) != 1 {
		t.Fatalf("want one container, got %d", len(cs))
	}
	return cs[0]
}

func TestDeploy_BaseIsNonRootReadOnly(t *testing.T) {
	b := loadBase(t)
	c := b.shop(t)
	pod := b.deployment.Spec.Template.Spec
	sc := c.SecurityContext

	if b.deployment.Spec.Replicas != 1 {
		t.Errorf("replicas = %d, want 1: the rate limiter's state is in the process (ADR 0040)", b.deployment.Spec.Replicas)
	}
	if pod.SecurityContext.RunAsNonRoot == nil || !*pod.SecurityContext.RunAsNonRoot || pod.SecurityContext.RunAsUser != shopUID {
		t.Errorf("pod must run as non-root uid %d", shopUID)
	}
	if sc.RunAsUser != 0 && sc.RunAsUser != shopUID {
		t.Errorf("container runAsUser = %d, want %d", sc.RunAsUser, shopUID)
	}
	if sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem {
		t.Error("readOnlyRootFilesystem must be true")
	}
	if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
		t.Error("allowPrivilegeEscalation must be false")
	}
	if !slices.Equal(sc.Capabilities.Drop, []string{"ALL"}) || len(sc.Capabilities.Add) != 0 {
		t.Errorf("capabilities: drop %v add %v, want drop ALL and add nothing", sc.Capabilities.Drop, sc.Capabilities.Add)
	}
	if pod.EnableServiceLinks == nil || *pod.EnableServiceLinks {
		t.Error("enableServiceLinks must be false")
	}

	for name, p := range map[string]probe{"liveness": c.LivenessProbe, "readiness": c.ReadinessProbe} {
		if p.HTTPGet == nil || p.HTTPGet.Port != shopPort || !strings.HasPrefix(p.HTTPGet.Path, "/") {
			t.Errorf("%s probe must be an httpGet on port %d", name, shopPort)
		}
	}
	if c.LivenessProbe.HTTPGet != nil && c.LivenessProbe.HTTPGet.Path != "/healthz" {
		t.Errorf("liveness path = %q: it must not depend on the database, so only /healthz", c.LivenessProbe.HTTPGet.Path)
	}
	if c.ReadinessProbe.HTTPGet != nil && c.ReadinessProbe.HTTPGet.Path != "/readyz" {
		t.Errorf("readiness path = %q, want /readyz (it pings the database)", c.ReadinessProbe.HTTPGet.Path)
	}
	if c.Resources.Requests["memory"] == "" || c.Resources.Limits["memory"] == "" || c.Resources.Requests["cpu"] == "" {
		t.Error("resources need CPU and memory requests and a memory limit")
	}

	// Drizzle's pattern (ADR 0094 there): one label, :latest from the node's own store, namespace from the kustomization.
	if want := map[string]string{"app": "shop3"}; !maps.Equal(b.deployment.Spec.Template.Metadata.Labels, want) ||
		!maps.Equal(b.deployment.Spec.Selector.MatchLabels, want) || !maps.Equal(b.service.Spec.Selector, want) {
		t.Errorf("labels and selectors must be exactly app: shop3")
	}
	if c.Image != "shop3:latest" || c.ImagePullPolicy != "IfNotPresent" {
		t.Errorf("image %q pull policy %q, want shop3:latest IfNotPresent", c.Image, c.ImagePullPolicy)
	}
	if b.kust.Namespace != "drizzle" {
		t.Errorf("namespace = %q, want drizzle", b.kust.Namespace)
	}
	if len(c.Ports) != 1 || c.Ports[0].ContainerPort != shopPort || len(b.service.Spec.Ports) != 1 || b.service.Spec.Ports[0].Port != shopPort {
		t.Errorf("the container and the Service must use port %d", shopPort)
	}
	for _, k := range b.kinds {
		if !slices.Contains([]string{"Deployment", "Service", "ConfigMap"}, k) {
			t.Errorf("the base holds a %s: it has no Ingress, Job, Secret or cluster-scoped object (ADR 0041)", k)
		}
	}
	if dockerfile, err := os.ReadFile("../../Dockerfile"); err != nil || !strings.Contains(string(dockerfile), "-u 10001 ") {
		t.Errorf("the Dockerfile must create uid %d (err %v)", shopUID, err)
	}
}

var (
	hex64      = regexp.MustCompile(`[0-9a-fA-F]{64}`)
	secretName = regexp.MustCompile(`(PASSWORD|SECRET|_KEY|_KEYS|_PIN|TOKEN)$`)
)

// The development values env.example and Compose carry (config's hosted check refuses each).
var devValues = []string{ //nolint:gosec // published development values, not secrets
	"dev-page-key-not-a-secret-0000-0000", "dev-admin-key-not-a-secret-0000", "dev-acquirer-key-not-a-secret-0000", "shop3:shop3", anvilKey[2:],
}

func TestDeploy_BaseHasNoSecretValues(t *testing.T) {
	b := loadBase(t)
	for _, dev := range devValues {
		if strings.Contains(strings.ToLower(b.text), dev) {
			t.Errorf("the base carries a development value, %q", dev)
		}
	}
	if hex64.MatchString(b.text) {
		t.Error("the base carries a 64-hex-digit string")
	}
	if strings.Contains(b.text, "-----BEGIN ") {
		t.Error("the base carries a PEM block")
	}

	c := b.shop(t)
	got := map[string]bool{}
	for _, e := range c.Env {
		ref := e.ValueFrom.SecretKeyRef
		if e.Value != "" && secretName.MatchString(e.Name) {
			t.Errorf("%s has a literal value; secrets come from a Secret", e.Name)
		}
		if ref.Key != "" {
			got[ref.Key] = true
			if ref.Name != secretRef || ref.Key != e.Name {
				t.Errorf("%s must come from the key %s of Secret %s", e.Name, e.Name, secretRef)
			}
			if want := slices.Contains(chainSecretKeys, ref.Key); ref.Optional != want {
				t.Errorf("%s: optional = %v, want %v (only the chain keys are optional)", e.Name, ref.Optional, want)
			}
		}
	}
	for _, key := range append(slices.Clone(secretKeys), chainSecretKeys...) {
		if !got[key] {
			t.Errorf("the Deployment does not read %s from Secret %s", key, secretRef)
		}
	}
	for name := range b.configMap.Data {
		if slices.Contains(secretKeys, name) || slices.Contains(chainSecretKeys, name) {
			t.Errorf("%s is a secret key and sits in the ConfigMap", name)
		}
	}
}

// hostedSecrets is what Drizzle's script supplies from the Secret: throwaway, none a development value.
var hostedSecrets = map[string]string{ //nolint:gosec // throwaway test values
	"SHOP3_DATABASE_URL":     "postgres://shop3:hosted-db-secret@postgres:5432/shop3?sslmode=disable",
	"SHOP3_API_KEYS":         "hosted-test-api-key-one",
	"SHOP3_ADMIN_KEY":        "hosted-test-admin-key-not-a-secret",
	"SHOP3_PAGE_KEY":         "hosted-test-page-key-not-a-secret-0000",
	"SHOP3_ACQUIRER_API_KEY": "hosted-test-acquirer-key-not-a-secret",
}

// setEnv gives Load exactly the ConfigMap plus the secrets, and nothing from the machine's own SHOP3_ variables.
func setEnv(t *testing.T, cm map[string]string) {
	t.Helper()
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "SHOP3_") {
			t.Setenv(name, "")
		}
	}
	for name, v := range hostedSecrets {
		t.Setenv(name, v)
	}
	for name, v := range cm {
		t.Setenv(name, v)
	}
}

// chainAddresses stand for an overlay's real addresses: valid, and none the local chain's.
var chainAddresses = map[string]string{
	"SHOP3_TOKEN_ADDRESS":  "0x" + strings.Repeat("11", 20),
	"SHOP3_WALLET_ADDRESS": "0x" + strings.Repeat("22", 20),
	"SHOP3_NFT_ADDRESS":    "0x" + strings.Repeat("33", 20),
}

// overlaid is the base ConfigMap with every placeholder filled, as an overlay does.
func overlaid(cm map[string]string) map[string]string {
	filled := maps.Clone(cm)
	for _, name := range placeholderURLs {
		filled[name] = "https://replaced.example"
	}
	maps.Copy(filled, chainAddresses)
	return filled
}

func TestDeploy_PlaceholdersFailHostedCheck(t *testing.T) {
	cm := loadBase(t).configMap.Data
	for _, name := range append(slices.Clone(placeholderURLs), placeholderAddresses...) {
		if cm[name] != "REPLACE_ME" {
			t.Fatalf("%s = %q in the base, want the REPLACE_ME placeholder", name, cm[name])
		}
	}
	if cm["SHOP3_ENV"] != "hosted" || cm["SHOP3_ACQUIRER"] != "network-sim" || cm["SHOP3_TRUST_PROXY"] != "1" {
		t.Fatalf("the base must set SHOP3_ENV=hosted, SHOP3_ACQUIRER=network-sim and SHOP3_TRUST_PROXY=1")
	}
	if cm["SHOP3_NFT_LIMIT_PER_ADDRESS"] != "3" || cm["SHOP3_NFT_LIMIT_PER_DAY"] != "50" || cm["SHOP3_MAX_GAS_GWEI"] != "5" {
		t.Fatalf("the base must set the mint limits 3 and 50 and the gas cap 5 gwei")
	}

	t.Run("as it stands", func(t *testing.T) {
		setEnv(t, cm)
		if _, err := config.Load(); err == nil {
			t.Fatal("the base with its secrets but no overlay started: the placeholders must refuse")
		}
	})
	for _, name := range append(slices.Clone(placeholderURLs), placeholderAddresses...) {
		t.Run(name, func(t *testing.T) {
			filled := overlaid(cm)
			filled[name] = cm[name]
			setEnv(t, filled)
			_, err := config.Load()
			if err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "REPLACE_ME") {
				t.Fatalf("with only %s left as a placeholder, Load = %v, want an error naming it and not its value", name, err)
			}
		})
	}
	t.Run("an overlay that sets the URLs and addresses starts, with the NFT route off", func(t *testing.T) {
		setEnv(t, overlaid(cm))
		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("the base plus https URLs, chain addresses and the five secrets does not start: %v", err)
		}
		if cfg.ChainRPCURL != "" {
			t.Fatal("no RPC URL is supplied, so the NFT route must be off")
		}
	})
	t.Run("an overlay with the chain on starts", func(t *testing.T) {
		filled := overlaid(cm)
		filled["SHOP3_CHAIN_RPC_URL"] = "https://rpc.example/v2/overlay-test-token"
		filled["SHOP3_WALLET_KEY"] = "0x" + strings.Repeat("11", 32)
		setEnv(t, filled)
		if _, err := config.Load(); err != nil {
			t.Fatalf("the base plus a chain overlay does not start: %v", err)
		}
	})
	t.Run("a Secret with the RPC URL but no wallet key is refused by name", func(t *testing.T) {
		filled := overlaid(cm)
		filled["SHOP3_CHAIN_RPC_URL"] = "https://rpc.example/v2/overlay-test-token"
		setEnv(t, filled)
		if _, err := config.Load(); err == nil || !strings.Contains(err.Error(), "SHOP3_WALLET_KEY") {
			t.Fatalf("Load = %v, want an error naming SHOP3_WALLET_KEY", err)
		}
	})
}

func TestDeploy_NoChainKeyValue(t *testing.T) {
	b := loadBase(t)
	if strings.Contains(strings.ToLower(b.text), anvilKey[2:]) {
		t.Error("the base carries Anvil's account 3 key")
	}
	for _, e := range b.shop(t).Env {
		if slices.Contains(chainSecretKeys, e.Name) && e.Value != "" {
			t.Errorf("%s has a literal value; it comes from the Secret", e.Name)
		}
	}
	for _, name := range chainSecretKeys {
		if _, ok := b.configMap.Data[name]; ok {
			t.Errorf("%s is in the ConfigMap", name)
		}
	}
}

func TestDeploy_GraceCoversShutdown(t *testing.T) {
	if got, want := loadBase(t).deployment.Spec.Template.Spec.TerminationGracePeriodSeconds, shutdownBudgetSeconds(t); got < want {
		t.Errorf("terminationGracePeriodSeconds = %d, want at least %d: the sum of the shutdown waits in cmd/shop3/main.go (ADR 0047)", got, want)
	}
}
