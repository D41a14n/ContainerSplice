package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"

	"containersplice.org/containersplice/internal/image"
)

// onbuildBase deliberately stores raw inherited triggers, including RUN. This
// models an external image and never executes any of the stored commands.
func onbuildBase(t *testing.T, triggers []string, configure func(*v1.Config)) string {
	t.Helper()
	base, err := image.Open("scratch", image.RemoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cf, err := base.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cf = cf.DeepCopy()
	cf.Config.OnBuild = append([]string(nil), triggers...)
	if configure != nil {
		configure(&cf.Config)
	}
	base, err = mutate.ConfigFile(base, cf)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "base")
	if err := image.WriteLayout(base, dir); err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(dir)
}

func onbuildConfig(t *testing.T, lay string) v1.Config {
	t.Helper()
	cf, err := msImage(t, lay).ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	return cf.Config
}

func onbuildEnv(t *testing.T, config v1.Config, name, want string) {
	t.Helper()
	var values []string
	for _, value := range config.Env {
		if strings.HasPrefix(value, name+"=") {
			values = append(values, strings.TrimPrefix(value, name+"="))
		}
	}
	if !reflect.DeepEqual(values, []string{want}) {
		t.Errorf("environment %s: got %v, want exactly [%q]", name, values, want)
	}
}

func onbuildFile(t *testing.T, lay, name, want string) {
	t.Helper()
	img := msImage(t, lay)
	var found *msFile
	for i := 0; i < nLayers(t, img); i++ {
		if entry := msFind(msLayer(t, img, i), name); entry != nil {
			found = entry
		}
	}
	if found == nil || found.body != want {
		t.Errorf("file %s: got %+v, want body %q", name, found, want)
	}
}

func TestOnbuildInheritedNetdataEnvAppliedBeforeChildExpansion(t *testing.T) {
	base := onbuildBase(t, []string{"ENV NETDATA_OFFICIAL_IMAGE=false"}, func(c *v1.Config) {
		c.Env = append(c.Env, "NETDATA_OFFICIAL_IMAGE=true")
	})
	code, _, errs, lay := msBuild(t, "FROM "+base+"\nENV OBSERVED=$NETDATA_OFFICIAL_IMAGE\nENV NETDATA_OFFICIAL_IMAGE=child\n", nil)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	c := onbuildConfig(t, lay)
	onbuildEnv(t, c, "OBSERVED", "false")
	onbuildEnv(t, c, "NETDATA_OFFICIAL_IMAGE", "child")
	if len(c.OnBuild) != 0 {
		t.Errorf("consumed triggers leaked into output: %v", c.OnBuild)
	}
}

func TestOnbuildScratchParentDefaultPathIsVisibleToTriggers(t *testing.T) {
	for _, tc := range []struct{ platform, want string }{
		{"linux/amd64", image.DefaultPath},
		{"windows/amd64", "unset"},
	} {
		t.Run(tc.platform, func(t *testing.T) {
			df := "FROM --platform=" + tc.platform + " scratch AS parent\nONBUILD ENV OBSERVED=${PATH:-unset}\nFROM parent\n"
			code, _, errs, lay := msBuild(t, df, nil)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errs)
			}
			onbuildEnv(t, onbuildConfig(t, lay), "OBSERVED", tc.want)
		})
	}
}

func TestOnbuildInheritedCopyUsesChildContextAndTriggerOrder(t *testing.T) {
	base := onbuildBase(t, []string{"ENV TARGET=/triggered", "COPY payload.txt $TARGET/payload.txt"}, nil)
	code, _, errs, lay := msBuild(t, "FROM "+base+"\nCOPY payload.txt /child.txt\n", map[string]string{"payload.txt": "child context bytes"})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	onbuildFile(t, lay, "triggered/payload.txt", "child context bytes")
	onbuildFile(t, lay, "child.txt", "child context bytes")
	if c := onbuildConfig(t, lay); len(c.OnBuild) != 0 {
		t.Errorf("inherited triggers not cleared: %v", c.OnBuild)
	}
}

func TestOnbuildExternalWorkingDirAndShellAreInherited(t *testing.T) {
	base := onbuildBase(t, []string{"COPY payload.txt inherited.txt"}, func(c *v1.Config) {
		c.WorkingDir = "/base/work"
		c.Shell = []string{"/custom-shell", "-c"}
	})
	code, _, errs, lay := msBuild(t, "FROM "+base+"\nCOPY payload.txt child.txt\nCMD echo ready\n", map[string]string{"payload.txt": "P"})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	onbuildFile(t, lay, "base/work/inherited.txt", "P")
	onbuildFile(t, lay, "base/work/child.txt", "P")
	c := onbuildConfig(t, lay)
	if c.WorkingDir != "/base/work" || !reflect.DeepEqual(c.Cmd, []string{"/custom-shell", "-c", "echo ready"}) {
		t.Errorf("working directory or shell inheritance: %+v", c)
	}
}

func TestOnbuildSameFileStageTriggersConsumedOnceAndNewTriggersStored(t *testing.T) {
	df := "FROM scratch AS producer\nONBUILD COPY payload.txt /first.txt\n" +
		"FROM producer AS middle\nONBUILD COPY payload.txt /second.txt\n" +
		"FROM middle\nCOPY payload.txt /own.txt\nONBUILD ENV NEXT=stored\n"
	code, _, errs, lay := msBuild(t, df, map[string]string{"payload.txt": "P"})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	for _, name := range []string{"first.txt", "second.txt", "own.txt"} {
		onbuildFile(t, lay, name, "P")
	}
	if n := nLayers(t, msImage(t, lay)); n != 3 {
		t.Errorf("triggers must run once, want three COPY layers, got %d", n)
	}
	if got := onbuildConfig(t, lay).OnBuild; !reflect.DeepEqual(got, []string{"ENV NEXT=stored"}) {
		t.Errorf("only newly authored triggers should remain: %v", got)
	}
}

func TestOnbuildRunPreflightHappensBeforeEarlierCopy(t *testing.T) {
	base := onbuildBase(t, []string{"COPY missing-from-context /first", "RUN echo must-never-run"}, nil)
	code, out, errs, lay := msBuild(t, "FROM "+base+"\nCOPY also-missing /child\n", nil)
	if code == 0 || !strings.Contains(strings.ToUpper(errs), "RUN") || !strings.Contains(strings.ToUpper(errs), "ONBUILD") {
		t.Fatalf("want inherited RUN rejection before COPY: exit %d, out %q, errors %s", code, out, errs)
	}
	if strings.Contains(errs, "no such file") || strings.Contains(errs, "no files matched") {
		t.Errorf("COPY evaluated before inherited trigger preflight: %s", errs)
	}
	if _, err := os.Stat(filepath.Join(lay, "index.json")); !os.IsNotExist(err) {
		t.Errorf("failed preflight must not write an output image: %v", err)
	}
}

func TestOnbuildIgnoreAllSkipsEnvAndRunButWarnsEvenWhenQuiet(t *testing.T) {
	for _, flag := range []string{"--onbuild=ignore", "--ignore-onbuild"} { // --onbuild (D-073) and its old spelling
		t.Run(flag, func(t *testing.T) {
			base := onbuildBase(t, []string{"ENV VALUE=trigger", "RUN echo must-never-run", "COPY missing /unexpected"}, func(c *v1.Config) {
				c.Env = append(c.Env, "VALUE=base")
			})
			code, _, errs, lay := msBuild(t, "FROM "+base+"\nENV OBSERVED=$VALUE\n", nil, flag, "--quiet")
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errs)
			}
			c := onbuildConfig(t, lay)
			onbuildEnv(t, c, "VALUE", "base")
			onbuildEnv(t, c, "OBSERVED", "base")
			if len(c.OnBuild) != 0 {
				t.Errorf("skipped triggers leaked into output: %v", c.OnBuild)
			}
			if !strings.Contains(strings.ToLower(errs), "warning") || !strings.Contains(errs, "RUN echo must-never-run") || !strings.Contains(errs, "ENV VALUE=trigger") {
				t.Errorf("explicit skip warning and skipped triggers must remain visible with --quiet: %s", errs)
			}
		})
	}
}

func TestOnbuildIgnoreWithoutEnvAppliesOnlyEnvAndClearsEverything(t *testing.T) {
	for _, flag := range []string{"--onbuild=env", "--ignore-onbuild-without-env"} { // --onbuild (D-073) and its old spelling
		t.Run(flag, func(t *testing.T) {
			base := onbuildBase(t, []string{"ENV FIRST=one", "COPY missing /unexpected", "RUN echo must-never-run", "ENV SECOND=$FIRST-two"}, nil)
			code, _, errs, lay := msBuild(t, "FROM "+base+"\nENV CHILD=$SECOND\n", nil, flag, "--quiet")
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errs)
			}
			c := onbuildConfig(t, lay)
			onbuildEnv(t, c, "FIRST", "one")
			onbuildEnv(t, c, "SECOND", "one-two")
			onbuildEnv(t, c, "CHILD", "one-two")
			if len(c.OnBuild) != 0 {
				t.Errorf("filtered triggers leaked into output: %v", c.OnBuild)
			}
			if n := nLayers(t, msImage(t, lay)); n != 0 {
				t.Errorf("non-ENV triggers must not add layers: %d", n)
			}
			if !strings.Contains(strings.ToLower(errs), "warning") || !strings.Contains(errs, "RUN echo must-never-run") || !strings.Contains(errs, "COPY missing") {
				t.Errorf("filtered trigger warning must remain visible with --quiet: %s", errs)
			}
		})
	}
}

func TestOnbuildIgnoreFlagsAreMutuallyExclusiveAndBuildOnly(t *testing.T) {
	code, _, errs, _ := msBuild(t, "FROM scratch\n", nil, "--ignore-onbuild", "--ignore-onbuild-without-env")
	if code == 0 || !strings.Contains(errs, "--ignore-onbuild") || !strings.Contains(errs, "--ignore-onbuild-without-env") {
		t.Errorf("mutually exclusive flags: exit %d: %s", code, errs)
	}
	ctx := t.TempDir()
	file := filepath.Join(ctx, "Dockerfile")
	if err := os.WriteFile(file, []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--ignore-onbuild", "--ignore-onbuild-without-env"} {
		var out, errb bytes.Buffer
		code := run([]string{"check", "-f", file, flag}, &out, &errb)
		if code == 0 || !strings.Contains(errb.String(), flag) {
			t.Errorf("check should reject build-only flag %s: exit %d: %s", flag, code, errb.String())
		}
	}
}

func TestOnbuildAuthoredRunCannotBeEnabledByIgnoreFlags(t *testing.T) {
	for _, extra := range [][]string{nil, {"--ignore-onbuild"}, {"--ignore-onbuild-without-env"}} {
		code, _, errs, _ := msBuild(t, "FROM scratch\nONBUILD RUN echo forbidden\n", nil, extra...)
		if code == 0 || !strings.Contains(strings.ToUpper(errs), "RUN") {
			t.Errorf("authored ONBUILD RUN must be rejected with %v: exit %d: %s", extra, code, errs)
		}
	}
}

func TestOnbuildInheritedMetadataSupportedAndChildOverrides(t *testing.T) {
	base := onbuildBase(t, []string{
		"LABEL source=inherited", "USER 12:34", "EXPOSE 8080", "VOLUME /data",
		"STOPSIGNAL SIGTERM", "SHELL [\"/trigger-shell\",\"-c\"]",
		"ENTRYPOINT [\"/program\"]", "CMD [\"inherited\"]", "HEALTHCHECK NONE",
	}, nil)
	code, _, errs, lay := msBuild(t, "FROM "+base+"\nCMD [\"child\"]\n", nil)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	c := onbuildConfig(t, lay)
	if c.Labels["source"] != "inherited" || c.User != "12:34" || c.StopSignal != "SIGTERM" {
		t.Errorf("inherited metadata: %+v", c)
	}
	if _, ok := c.ExposedPorts["8080/tcp"]; !ok {
		t.Errorf("missing inherited exposed port: %v", c.ExposedPorts)
	}
	if _, ok := c.Volumes["/data"]; !ok {
		t.Errorf("missing inherited volume: %v", c.Volumes)
	}
	if !reflect.DeepEqual(c.Shell, []string{"/trigger-shell", "-c"}) || !reflect.DeepEqual(c.Entrypoint, []string{"/program"}) || !reflect.DeepEqual(c.Cmd, []string{"child"}) {
		t.Errorf("inherited commands and child override: %+v", c)
	}
	if c.Healthcheck == nil || !reflect.DeepEqual(c.Healthcheck.Test, []string{"NONE"}) {
		t.Errorf("inherited disabled healthcheck: %+v", c.Healthcheck)
	}
	if len(c.OnBuild) != 0 {
		t.Errorf("consumed metadata triggers leaked into output: %v", c.OnBuild)
	}
}

func TestOnbuildInheritedEmptyCommandsClearBaseCommands(t *testing.T) {
	base := onbuildBase(t, []string{"ENTRYPOINT []", "CMD []"}, func(c *v1.Config) {
		c.Entrypoint = []string{"/base-entrypoint"}
		c.Cmd = []string{"base-argument"}
	})
	code, _, errs, lay := msBuild(t, "FROM "+base+"\n", nil)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	c := onbuildConfig(t, lay)
	if len(c.Entrypoint) != 0 || len(c.Cmd) != 0 {
		t.Errorf("explicit empty inherited commands must clear base commands: entrypoint=%v cmd=%v", c.Entrypoint, c.Cmd)
	}
}

func TestOnbuildInheritedEmptyEntrypointAloneClearsBaseCmdUnlessChildSetsCmd(t *testing.T) {
	base := onbuildBase(t, []string{"ENTRYPOINT []"}, func(c *v1.Config) {
		c.Entrypoint = []string{"/base-entrypoint"}
		c.Cmd = []string{"base-argument"}
	})
	for _, tc := range []struct {
		name  string
		child string
		want  []string
	}{
		{name: "clears inherited default command"},
		{name: "preserves explicit child command", child: "CMD [\"child\"]\n", want: []string{"child"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, _, errs, lay := msBuild(t, "FROM "+base+"\n"+tc.child, nil)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errs)
			}
			c := onbuildConfig(t, lay)
			if len(c.Entrypoint) != 0 {
				t.Errorf("explicit empty ENTRYPOINT must clear base entrypoint: %v", c.Entrypoint)
			}
			if !reflect.DeepEqual(c.Cmd, tc.want) {
				t.Errorf("CMD after empty inherited ENTRYPOINT: got %v, want %v", c.Cmd, tc.want)
			}
			if len(c.OnBuild) != 0 {
				t.Errorf("consumed trigger leaked into output: %v", c.OnBuild)
			}
		})
	}
}

func TestOnbuildInheritedCopyFromStageBuildsItsDependency(t *testing.T) {
	base := onbuildBase(t, []string{"COPY --from=artifact /out/payload.txt /copied.txt"}, nil)
	df := "FROM scratch AS artifact\nCOPY payload.txt /out/payload.txt\nFROM " + base + "\n"
	code, _, errs, lay := msBuild(t, df, map[string]string{"payload.txt": "artifact bytes"})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	onbuildFile(t, lay, "copied.txt", "artifact bytes")
	if n := nLayers(t, msImage(t, lay)); n != 1 {
		t.Errorf("output should contain only trigger COPY layer, got %d", n)
	}
	if got := onbuildConfig(t, lay).OnBuild; len(got) != 0 {
		t.Errorf("consumed COPY --from trigger was not cleared: %v", got)
	}
}

func TestOnbuildUnusedExternalStageDoesNotFetchBase(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unused base must not be fetched", http.StatusNotFound)
	}))
	defer srv.Close()
	base := strings.TrimPrefix(srv.URL, "http://") + "/unused:latest"
	code, _, errs, lay := msBuild(t, "FROM "+base+" AS unused\nFROM scratch\nENV OUTPUT=yes\n", nil, "--insecure")
	if code != 0 {
		t.Fatalf("unused stage should not fail the output build: exit %d: %s", code, errs)
	}
	if got := requests.Load(); got != 0 {
		t.Errorf("unused external base received %d requests", got)
	}
	onbuildEnv(t, onbuildConfig(t, lay), "OUTPUT", "yes")
}

func TestOnbuildUnsupportedInheritedOptionFailsWithoutOutput(t *testing.T) {
	base := onbuildBase(t, []string{"HEALTHCHECK --start-interval=1s CMD [\"/check\"]"}, nil)
	code, out, errs, lay := msBuild(t, "FROM "+base+"\n", nil)
	if code == 0 || !strings.Contains(errs, "start-interval") {
		t.Fatalf("unsupported inherited option should fail clearly: exit %d, out %q, stderr %s", code, out, errs)
	}
	if _, err := os.Stat(filepath.Join(lay, "index.json")); !os.IsNotExist(err) {
		t.Errorf("unsupported trigger must not write an image: %v", err)
	}
}
