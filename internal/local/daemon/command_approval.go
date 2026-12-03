package daemon

import (
	"context"
	"encoding/json"
	"os/exec"
	"runtime"
	"strings"

	"connie/internal/local/host"
)

func promptCommandApproval(ctx context.Context, command, cwd string) (bool, error) {
	if runtime.GOOS != "darwin" {
		return false, host.ErrUnavailable
	}
	request, err := json.Marshal(map[string]string{"command": command, "cwd": cwd})
	if err != nil {
		return false, err
	}
	// The Daemon reads the result directly from the native modal. Local
	// Workbench HTTP requests are not evidence of a user's confirmation.
	prompt := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript")
	prompt.Stdin = strings.NewReader("const request = " + string(request) + ";\n" + commandApprovalDialog)
	output, err := prompt.Output()
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(output)) == "approved", nil
}

const commandApprovalDialog = `
ObjC.import("AppKit");

const application = $.NSApplication.sharedApplication;
application.setActivationPolicy($.NSApplicationActivationPolicyAccessory);

const alert = $.NSAlert.alloc.init;
alert.messageText = "Connie · Router 命令审批";
alert.informativeText = "批准后，下面这条命令将在当前沙箱外执行一次。";
alert.alertStyle = $.NSAlertStyleWarning;
const reject = alert.addButtonWithTitle("拒绝");
const approve = alert.addButtonWithTitle("批准本次");
reject.keyEquivalent = "\r";
approve.keyEquivalent = "";

const frame = $.NSMakeRect(0, 0, 520, 200);
const scroll = $.NSScrollView.alloc.initWithFrame(frame);
scroll.hasVerticalScroller = true;
scroll.borderType = $.NSBezelBorder;
const preview = $.NSTextView.alloc.initWithFrame(frame);
preview.editable = false;
preview.selectable = true;
preview.verticallyResizable = true;
preview.autoresizingMask = $.NSViewWidthSizable;
preview.font = $.NSFont.userFixedPitchFontOfSize(12);
preview.string = "工作目录\n" + request.cwd + "\n\n命令\n" + request.command;
scroll.documentView = preview;
alert.accessoryView = scroll;

application.activateIgnoringOtherApps(true);
alert.runModal === $.NSAlertSecondButtonReturn ? "approved" : "rejected";
`
