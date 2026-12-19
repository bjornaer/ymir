// Everything the editor knows about Ymir comes from `ymir lsp`.
const vscode = require("vscode");
const { LanguageClient } = require("vscode-languageclient/node");

let client;

exports.activate = async () => {
    const command = vscode.workspace.getConfiguration("ymir").get("path");
    client = new LanguageClient(
        "ymir",
        "Ymir",
        { command, args: ["lsp"] },
        { documentSelector: [{ scheme: "file", language: "ymir" }] },
    );
    try {
        await client.start();
    } catch (err) {
        vscode.window.showErrorMessage(
            `Cannot run \`${command} lsp\`: ${err.message}. Install Ymir 1.0 or later, or set ymir.path.`,
        );
    }
};

exports.deactivate = () => client?.isRunning() && client.stop();
