package validator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	envoybootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/kgateway-dev/kgateway/v2/pkg/xds/bootstrap"
)

// ErrInvalidBootstrap is returned when Envoy rejects a proxy bootstrap, or crashes on it.
var ErrInvalidBootstrap = errors.New("Envoy rejected the bootstrap") //nolint:staticcheck // ST1005: the message starts with a proper noun

// ErrBootstrapValidatorUnavailable is returned when the controller cannot run Envoy
// to validate any proxy bootstrap until its Deployment or settings change. This
// happens when:
//   - the Envoy binary, the docker CLI or the Envoy image's entrypoint is missing or
//     cannot be run
//   - the controller cannot write its temporary files
//   - the configured validator cannot validate bootstraps
var ErrBootstrapValidatorUnavailable = errors.New("the controller cannot run Envoy to validate the bootstrap")

const (
	// validationNodeID is the node id set on the copy of a proxy bootstrap that is
	// validated. The proxy gets its own node id from --service-node.
	validationNodeID = "bootstrap-validation"
	// binaryValidationTimeout limits one run of the Envoy binary. Envoy validates a
	// bootstrap in well under a second. The extra time allows for a busy controller.
	binaryValidationTimeout = 30 * time.Second
	// dockerValidationTimeout limits one run of Envoy in docker, which can include
	// pulling the image.
	dockerValidationTimeout = 5 * time.Minute
)

// BootstrapValidator validates the bootstrap a managed proxy starts with.
type BootstrapValidator interface {
	// ValidateBootstrap runs envoy --mode validate on a copy of bootstrap that is
	// changed to match what the proxy pod runs. Envoy opens each TLS file the bootstrap
	// names, so validation fails when the controller container does not have one.
	// It returns an error that wraps:
	//   - ErrInvalidBootstrap when Envoy rejects or crashes on the bootstrap.
	//   - ErrBootstrapValidatorUnavailable when the controller cannot run Envoy for
	//     any bootstrap until its Deployment or settings change.
	//   - ctx.Err() when ctx ends first.
	// Any other error means Envoy did not finish for a temporary reason, such as a full
	// disk, the timeout, or Envoy being killed for using too much memory. Validating
	// again can succeed.
	ValidateBootstrap(ctx context.Context, bootstrap *envoybootstrapv3.Bootstrap) error
}

var (
	_ BootstrapValidator = &binaryValidator{}
	_ BootstrapValidator = &dockerValidator{}
)

// ValidateBootstrap validates bootstrap with the Envoy binary.
func (b *binaryValidator) ValidateBootstrap(ctx context.Context, bs *envoybootstrapv3.Bootstrap) error {
	return validateProxyBootstrap(ctx, bs, binaryValidationTimeout, func(ctx context.Context, _ string, args []string, config []byte) (string, error) {
		cmd := exec.CommandContext(ctx, b.path, args...) //nolint:gosec // G204: envoy binary with controlled args for config validation
		cmd.Env = append(cmd.Env, "ENVOY_DYNAMIC_MODULES_SEARCH_PATH=/usr/local/lib")
		return runEnvoy(cmd, config)
	})
}

// ValidateBootstrap validates bootstrap with Envoy in the validator's image, mounting
// the placeholder files at the same path in the container.
func (d *dockerValidator) ValidateBootstrap(ctx context.Context, bs *envoybootstrapv3.Bootstrap) error {
	return validateProxyBootstrap(ctx, bs, dockerValidationTimeout, func(ctx context.Context, dir string, args []string, config []byte) (string, error) {
		// Run Envoy in the image, with the placeholder files mounted.
		dockerArgs := []string{"run", "--rm", "-i"}
		if d.pull != "" {
			dockerArgs = append(dockerArgs, "--pull", d.pull)
		}
		dockerArgs = append(dockerArgs, "-v", dir+":"+dir+":ro", "--entrypoint", "/usr/local/bin/envoy", d.img)
		cmd := exec.CommandContext(ctx, "docker", append(dockerArgs, args...)...) //nolint:gosec // G204: docker command with controlled args for config validation
		stderr, err := runEnvoy(cmd, config)

		// Exit codes 125 to 127 come from docker, not Envoy:
		//   - 125: docker cannot run the container, for example when the daemon is
		//     unreachable or the pull fails.
		//   - 126 or 127: the image's Envoy cannot be run or is missing.
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			msg := strings.TrimSpace(stderr)
			switch exitErr.ExitCode() {
			case 125:
				return stderr, fmt.Errorf("docker could not run the Envoy container: %s", msg)
			case 126, 127:
				return stderr, fmt.Errorf("%w: the image %s cannot run /usr/local/bin/envoy: %s", ErrBootstrapValidatorUnavailable, d.img, msg)
			}
		}
		return stderr, err
	})
}

// runEnvoy runs cmd with config on stdin and returns its stderr.
func runEnvoy(cmd *exec.Cmd, config []byte) (string, error) {
	var stderr bytes.Buffer
	cmd.Stdin = bytes.NewReader(config)
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stderr.String(), err
}

// envoyRunner runs Envoy with args and config on stdin, and returns its stderr. dir
// holds the placeholder files the config refers to.
type envoyRunner func(ctx context.Context, dir string, args []string, config []byte) (string, error)

// validateProxyBootstrap prepares a copy of bs to match what the proxy pod runs,
// validates it with run within timeout, and interprets Envoy's output.
func validateProxyBootstrap(ctx context.Context, bs *envoybootstrapv3.Bootstrap, timeout time.Duration, run envoyRunner) error {
	// Create the directory for the placeholder files. Envoy in the validator's image
	// runs as its own user. A bind mount on Linux keeps the directory's owner and mode,
	// so other users must be able to open the directory.
	dir, err := os.MkdirTemp("", "kgateway-bootstrap-validation-")
	if err != nil {
		return fileError("failed to create a directory for bootstrap validation", err)
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // G302: the directory holds only empty placeholder files
		return fileError("failed to make the bootstrap validation directory readable", err)
	}

	// Validate the copy. When the bootstrap sets a log format, Envoy runs with it. The
	// log format comes from the GatewayParameters logFormat or an overlay, and a log
	// format Envoy rejects stops the proxy from starting.
	config, err := prepareProxyBootstrap(bs, dir)
	if err != nil {
		return err
	}
	logFormat := bs.GetApplicationLogConfig().GetLogFormat()
	err = runValidation(ctx, dir, config, logFormat == nil, timeout, run)
	if logFormat == nil || !errors.Is(err, ErrInvalidBootstrap) {
		return err
	}

	// Envoy writes its reason with the proxy's log format, which can leave the reason
	// out. Validate again without the log format to get a readable reason:
	//   - When this run is rejected too, its error is returned.
	//   - Otherwise the first error is returned. When this run passes, Envoy rejected
	//     the log format itself. Envoy writes that reason before it applies the log
	//     format, so the first reason is readable.
	plain := proto.CloneOf(bs)
	plain.ApplicationLogConfig.LogFormat = nil
	plainConfig, prepareErr := prepareProxyBootstrap(plain, dir)
	if prepareErr != nil {
		return err
	}
	if plainErr := runValidation(ctx, dir, plainConfig, true, timeout, run); errors.Is(plainErr, ErrInvalidBootstrap) {
		return plainErr
	}
	return err
}

// runValidation runs Envoy on config at critical log level, as xDS validation does,
// and interprets its output. The run is stopped after timeout. bareLogFormat sets
// --log-format so that Envoy writes only its reason. Envoy refuses --log-format when
// the config sets a log format.
func runValidation(ctx context.Context, dir string, config []byte, bareLogFormat bool, timeout time.Duration, run envoyRunner) error {
	// Run Envoy.
	args := []string{"--mode", "validate", "--config-path", "/dev/fd/0", "-l", "critical"}
	if bareLogFormat {
		args = append(args, "--log-format", "%v")
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stderr, err := run(runCtx, dir, args, config)

	// Interpret a failure.
	if err == nil {
		return nil
	}
	return classifyRunError(ctx, runCtx, timeout, stderr, err)
}

// classifyRunError returns the error to report for a run of Envoy that failed with
// err. ctx is the caller's context. runCtx is the run's context, which adds the
// timeout. The context checks come first, because a process killed when a context
// ends exits with SIGKILL.
func classifyRunError(ctx, runCtx context.Context, timeout time.Duration, stderr string, err error) error {
	// The caller stopped waiting, or the run took too long.
	if ctx.Err() != nil {
		return fmt.Errorf("bootstrap validation stopped: %w", ctx.Err())
	}
	if runCtx.Err() != nil {
		return fmt.Errorf("Envoy did not finish validating the bootstrap within %s", timeout) //nolint:staticcheck // ST1005: the message starts with a proper noun
	}

	// Envoy did not start, or docker failed before running it.
	exitErr, exited := errors.AsType[*exec.ExitError](err)
	if !exited {
		switch {
		case errors.Is(err, ErrBootstrapValidatorUnavailable):
			return err
		case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission):
			return fmt.Errorf("%w: %w", ErrBootstrapValidatorUnavailable, err)
		}
		return fmt.Errorf("failed to run Envoy to validate the bootstrap: %w", err)
	}

	// Envoy exited on its own, with its reason in stderr.
	msg := extractEnvoyError(stderr)
	if msg == "" {
		msg = stderr
	}
	msg = normalizeEnvoyError(msg)

	// SIGKILL comes from outside Envoy, most likely the out-of-memory killer, so the
	// bootstrap may be fine. Another signal is a crash, which the proxy would hit too.
	if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		if status.Signal() == syscall.SIGKILL {
			return errors.New("Envoy was killed while validating the bootstrap, possibly because the controller ran out of memory") //nolint:staticcheck // ST1005: the message starts with a proper noun
		}
		if msg == "" {
			return fmt.Errorf("%w: Envoy crashed with signal %q", ErrInvalidBootstrap, status.Signal())
		}
		return fmt.Errorf("%w: Envoy crashed with signal %q: %s", ErrInvalidBootstrap, status.Signal(), msg)
	}

	// Otherwise Envoy rejected the bootstrap.
	if msg == "" {
		msg = exitErr.Error()
	}
	return fmt.Errorf("%w: %s", ErrInvalidBootstrap, msg)
}

// fileError wraps err from writing the validator's temporary files. A permission
// error, a missing directory or a read-only file system fails the same way every time,
// so for those the returned error wraps ErrBootstrapValidatorUnavailable. Another
// failure, such as a full disk, can be temporary.
func fileError(msg string, err error) error {
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EROFS) {
		return fmt.Errorf("%w: %s: %w", ErrBootstrapValidatorUnavailable, msg, err)
	}
	return fmt.Errorf("%s: %w", msg, err)
}

// prepareProxyBootstrap returns a copy of bs, as proto JSON, with the changes that
// let envoy --mode validate check it as the proxy pod runs it:
//   - a placeholder node id, which the proxy gets from --service-node;
//   - the SYSTEM_CA_CERT placeholder secret, which envoyinit adds in the pod;
//   - each path_config_source path pointed at an empty file in dir, because Envoy
//     requires the file to exist but does not read it in validate mode.
//
// TLS files are left as paths, so Envoy opens them where the controller runs it.
func prepareProxyBootstrap(bs *envoybootstrapv3.Bootstrap, dir string) ([]byte, error) {
	// Set the node id and the system CA secret.
	clone := proto.CloneOf(bs)
	if clone.Node == nil {
		clone.Node = &envoycorev3.Node{}
	}
	clone.Node.Id = validationNodeID
	if clone.StaticResources == nil {
		clone.StaticResources = &envoybootstrapv3.Bootstrap_StaticResources{}
	}
	clone.StaticResources.Secrets = append(clone.StaticResources.Secrets, bootstrap.SystemCAValidationSecretPlaceholder())

	// Point each file-based config source at an empty placeholder file.
	placeholders := map[string]string{}
	err := rewriteConfigSourcePaths(clone.ProtoReflect(), func(path string) (string, error) {
		if p, ok := placeholders[path]; ok {
			return p, nil
		}
		p := filepath.Join(dir, strconv.Itoa(len(placeholders))+filepath.Ext(path))
		// Envoy may run as another user, as in the validator's image.
		if err := os.WriteFile(p, nil, 0o644); err != nil { //nolint:gosec // G306: the placeholder is empty
			return "", fileError("failed to write a placeholder for "+path, err)
		}
		placeholders[path] = p
		return p, nil
	})
	if err != nil {
		return nil, err
	}

	return protojson.Marshal(clone)
}

// rewriteConfigSourcePaths sets each file path of a ConfigSource in m to what rewrite
// returns for it, including in messages packed in an Any.
func rewriteConfigSourcePaths(m protoreflect.Message, rewrite func(string) (string, error)) error {
	return walkMessages(m, func(msg protoreflect.Message) error {
		if cs, ok := msg.Interface().(*envoycorev3.ConfigSource); ok {
			return rewriteConfigSource(cs, rewrite)
		}
		return nil
	})
}

// rewriteConfigSource rewrites the file path of cs, if it has one.
func rewriteConfigSource(cs *envoycorev3.ConfigSource, rewrite func(string) (string, error)) error {
	var err error
	switch spec := cs.GetConfigSourceSpecifier().(type) {
	case *envoycorev3.ConfigSource_PathConfigSource:
		if spec.PathConfigSource.GetPath() != "" {
			spec.PathConfigSource.Path, err = rewrite(spec.PathConfigSource.GetPath())
		}
	case *envoycorev3.ConfigSource_Path:
		// The deprecated path field still configures a file source.
		if spec.Path != "" { //nolint:staticcheck // SA1019: see above
			spec.Path, err = rewrite(spec.Path) //nolint:staticcheck // SA1019: see above
		}
	}
	return err
}

// walkMessages calls visit on m and on each message inside it, parents first. It
// unpacks each message in an Any, and packs it again after the visits.
func walkMessages(m protoreflect.Message, visit func(protoreflect.Message) error) error {
	// Walk the message packed in an Any.
	if a, ok := m.Interface().(*anypb.Any); ok {
		inner, err := a.UnmarshalNew()
		if err != nil {
			return fmt.Errorf("failed to unpack %s: %w", a.GetTypeUrl(), err)
		}
		if err := walkMessages(inner.ProtoReflect(), visit); err != nil {
			return err
		}
		a.Value, err = proto.MarshalOptions{Deterministic: true}.Marshal(inner)
		return err
	}

	// Visit m, then each message in its fields, lists and maps.
	if err := visit(m); err != nil {
		return err
	}
	var err error
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList() && fd.Message() != nil:
			list := v.List()
			for i := 0; i < list.Len() && err == nil; i++ {
				err = walkMessages(list.Get(i).Message(), visit)
			}
		case fd.IsMap() && fd.MapValue().Message() != nil:
			v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
				err = walkMessages(mv.Message(), visit)
				return err == nil
			})
		case !fd.IsList() && !fd.IsMap() && fd.Message() != nil:
			err = walkMessages(v.Message(), visit)
		}
		return err == nil
	})
	return err
}

// Placeholders for the per-Gateway values in a proxy bootstrap.
const (
	localClusterPlaceholder = "kgateway-validation-local-cluster"
	nodeClusterPlaceholder  = "kgateway-validation-node-cluster"
	rolePlaceholder         = "kgateway-validation-role"
)

// errPlaceholderInBootstrap is returned for a bootstrap that already holds a
// placeholder. Replacing a value with that placeholder would make two different
// strings equal.
var errPlaceholderInBootstrap = errors.New("the bootstrap holds a validation placeholder")

// withIdentityPlaceholders returns a copy of bs with its per-Gateway values replaced
// with placeholders, so that Gateways that differ only in these values share one
// validation result:
//   - cluster_manager.local_cluster_name
//   - node.cluster
//   - the role string in node.metadata
//
// Every string equal to one of these values is replaced, including map keys and
// strings inside an Any. Equal strings stay equal and different strings stay
// different, so Envoy accepts or rejects the copy as it would bs. A value that two of
// these fields hold gets the first field's placeholder.
//
// The returned replacer puts the real values back in a text, such as Envoy's
// rejection. When bs has none of these values, bs and a nil replacer are returned.
func withIdentityPlaceholders(bs *envoybootstrapv3.Bootstrap) (*envoybootstrapv3.Bootstrap, *strings.Replacer, error) {
	// Map each per-Gateway value to its placeholder.
	values := []struct{ value, placeholder string }{
		{bs.GetClusterManager().GetLocalClusterName(), localClusterPlaceholder},
		{bs.GetNode().GetCluster(), nodeClusterPlaceholder},
		{bs.GetNode().GetMetadata().GetFields()["role"].GetStringValue(), rolePlaceholder},
	}
	toPlaceholder := map[string]string{}
	var restore []string
	for _, v := range values {
		if _, seen := toPlaceholder[v.value]; v.value == "" || seen {
			continue
		}
		toPlaceholder[v.value] = v.placeholder
		restore = append(restore, v.placeholder, v.value)
	}
	if len(toPlaceholder) == 0 {
		return bs, nil, nil
	}

	// Replace the values in a copy.
	replace := func(s string) (string, error) {
		if p, ok := toPlaceholder[s]; ok {
			return p, nil
		}
		if s == localClusterPlaceholder || s == nodeClusterPlaceholder || s == rolePlaceholder {
			return "", errPlaceholderInBootstrap
		}
		return s, nil
	}
	clone := proto.CloneOf(bs)
	err := walkMessages(clone.ProtoReflect(), func(m protoreflect.Message) error {
		return replaceStrings(m, replace)
	})
	if err != nil {
		return nil, nil, err
	}
	return clone, strings.NewReplacer(restore...), nil
}

// replaceStrings replaces each string that m holds in its own fields: string fields,
// string list elements, and string map keys and values. It does not look inside the
// messages in m.
func replaceStrings(m protoreflect.Message, replace func(string) (string, error)) error {
	var err error
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsMap():
			err = replaceMapStrings(fd, v.Map(), replace)
		case fd.IsList() && fd.Kind() == protoreflect.StringKind:
			list := v.List()
			for i := 0; i < list.Len() && err == nil; i++ {
				var s string
				if s, err = replace(list.Get(i).String()); err == nil {
					list.Set(i, protoreflect.ValueOfString(s))
				}
			}
		case !fd.IsList() && fd.Kind() == protoreflect.StringKind:
			var s string
			if s, err = replace(v.String()); err == nil {
				m.Set(fd, protoreflect.ValueOfString(s))
			}
		}
		return err == nil
	})
	return err
}

// replaceMapStrings replaces the string keys and string values of mp. fd is the
// map's field.
func replaceMapStrings(fd protoreflect.FieldDescriptor, mp protoreflect.Map, replace func(string) (string, error)) error {
	// Collect the keys first, because a map must not change while it is ranged over.
	stringKeys := fd.MapKey().Kind() == protoreflect.StringKind
	stringValues := fd.MapValue().Kind() == protoreflect.StringKind
	if !stringKeys && !stringValues {
		return nil
	}
	var keys []protoreflect.MapKey
	mp.Range(func(k protoreflect.MapKey, _ protoreflect.Value) bool {
		keys = append(keys, k)
		return true
	})

	// Replace each entry.
	for _, k := range keys {
		newK, v := k, mp.Get(k)
		if stringKeys {
			s, err := replace(k.String())
			if err != nil {
				return err
			}
			newK = protoreflect.ValueOfString(s).MapKey()
		}
		if stringValues {
			s, err := replace(v.String())
			if err != nil {
				return err
			}
			v = protoreflect.ValueOfString(s)
		}
		mp.Clear(k)
		mp.Set(newK, v)
	}
	return nil
}
