package cmdutils

import (
"errors"
"testing"
)

func TestRunErrorNilReceiver(t *testing.T) {
var e *RunError

if got := e.Error(); got != "" {
t.Fatalf("expected empty Error() for nil receiver, got %q", got)
}
if got := e.PrettyCommand(); got != "RunError is nil" {
t.Fatalf("expected PrettyCommand() = %q for nil receiver, got %q", "RunError is nil", got)
}
if got := e.OutputString(); got != "" {
t.Fatalf("expected empty OutputString() for nil receiver, got %q", got)
}
if got := e.Cause(); got != nil {
t.Fatalf("expected nil Cause() for nil receiver, got %v", got)
}
}

func TestRunErrorMethods(t *testing.T) {
innerErr := errors.New("exit status 1")
stackErr := errors.New("stack trace")

tests := []struct {
name           string
err            *RunError
wantPrettyCmd  string
wantError      string
wantOutput     string
wantCause      error
}{
{
name:          "empty command slice",
err:           &RunError{inner: innerErr},
wantPrettyCmd: "no command args",
wantError:     `command "no command args" failed with error: exit status 1`,
wantOutput:    "",
wantCause:     nil,
},
{
name:          "single command without args",
err:           &RunError{command: []string{"ls"}, output: []byte("out"), inner: innerErr, stackTrace: stackErr},
wantPrettyCmd: "ls",
wantError:     `command "ls" failed with error: exit status 1`,
wantOutput:    "out",
wantCause:     stackErr,
},
{
name:          "command with multiple args",
err:           &RunError{command: []string{"echo", "hello world", "foo"}, output: []byte("hello world foo\n"), inner: innerErr},
wantPrettyCmd: `"echo" "hello world" "foo"`,
wantError:     `command ""echo" "hello world" "foo"" failed with error: exit status 1`,
wantOutput:    "hello world foo\n",
wantCause:     nil,
},
}

for _, tc := range tests {
t.Run(tc.name, func(t *testing.T) {
if got := tc.err.PrettyCommand(); got != tc.wantPrettyCmd {
t.Errorf("PrettyCommand() = %q, want %q", got, tc.wantPrettyCmd)
}
if got := tc.err.Error(); got != tc.wantError {
t.Errorf("Error() = %q, want %q", got, tc.wantError)
}
if got := tc.err.OutputString(); got != tc.wantOutput {
t.Errorf("OutputString() = %q, want %q", got, tc.wantOutput)
}
if got := tc.err.Cause(); got != tc.wantCause {
t.Errorf("Cause() = %v, want %v", got, tc.wantCause)
}
})
}
}

func TestPrettyCommand(t *testing.T) {
tests := []struct {
name     string
quoteAll bool
cmd      string
args     []string
want     string
}{
{
name:     "quoteAll false without whitespace",
quoteAll: false,
cmd:      "kubectl",
args:     []string{"get", "pods"},
want:     "kubectl get pods",
},
{
name:     "quoteAll false with whitespace arg",
quoteAll: false,
cmd:      "echo",
args:     []string{"hello world", "plain", "tab\there"},
want:     `echo "hello world" plain "tab\there"`,
},
{
name:     "quoteAll true quotes command and all args",
quoteAll: true,
cmd:      "kubectl",
args:     []string{"get", "pods", "my pod"},
want:     `"kubectl" "get" "pods" "my pod"`,
},
}

for _, tc := range tests {
t.Run(tc.name, func(t *testing.T) {
if got := PrettyCommand(tc.quoteAll, tc.cmd, tc.args...); got != tc.want {
t.Errorf("PrettyCommand(%v, %q, %v) = %q, want %q", tc.quoteAll, tc.cmd, tc.args, got, tc.want)
}
})
}
}