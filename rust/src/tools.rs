//! What tool handlers receive and return.

use crate::rpc::Peer;
use crate::types::{self, ContentBlock, ContentBlockType, ToolOutcome};

/// Largest bash output returned inline (as Go Core).
pub const INLINE_RESULT_BYTES: usize = 48 * 1024;

/// The call a tool handler serves.
#[derive(Debug, Clone)]
pub struct ToolContext {
    session_id: String,
    tool_call_id: String,
    permission: Option<types::ToolPermission>,
    peer: Option<Peer>,
}

impl ToolContext {
    pub(crate) fn new(
        session_id: String,
        tool_call_id: String,
        permission: Option<types::ToolPermission>,
        peer: Option<Peer>,
    ) -> Self {
        ToolContext {
            session_id,
            tool_call_id,
            permission,
            peer,
        }
    }

    /// The session of the call.
    pub fn session_id(&self) -> &str {
        &self.session_id
    }

    /// The call's id.
    pub fn tool_call_id(&self) -> &str {
        &self.tool_call_id
    }

    /// The permission the harness sent with the call.
    pub fn permission(&self) -> Option<&types::ToolPermission> {
        self.permission.as_ref()
    }

    /// Sends `tool.progress` for this call (best effort).
    pub fn progress(&self, message: &str) {
        if let Some(peer) = &self.peer {
            crate::client::progress(peer, &self.session_id, &self.tool_call_id, message);
        }
    }
}

/// A text content block.
pub fn text(text: impl Into<String>) -> ContentBlock {
    ContentBlock {
        r#type: ContentBlockType::Text,
        text: Some(text.into()),
        data: None,
        mime_type: None,
        url: None,
        artifact_id: None,
    }
}

/// bash output, rendered as Go Core renders it: stdout, stderr, `exit_code: N`.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct BashResult {
    /// Standard output.
    pub stdout: String,
    /// Standard error.
    pub stderr: String,
    /// The exit code.
    pub exit_code: i32,
    /// The handler already cut the output short.
    pub truncated: bool,
}

/// What a tool handler returns: outcome `succeeded`.
#[derive(Debug, Clone, PartialEq)]
pub enum ToolOutput {
    /// One text block.
    Text(String),
    /// Content blocks.
    Content(Vec<ContentBlock>),
    /// bash output; beyond [`INLINE_RESULT_BYTES`] (or `truncated`) it is cut to Core's preview.
    Bash(BashResult),
    /// Content with artifacts, optionally reported to the model as a tool error.
    Full {
        /// The content blocks.
        content: Vec<ContentBlock>,
        /// Reported to the model as a tool error (outcome still `succeeded`).
        is_error: bool,
        /// Uploaded artifacts the result references.
        artifacts: Vec<types::ArtifactRef>,
    },
}

impl From<String> for ToolOutput {
    fn from(text: String) -> Self {
        ToolOutput::Text(text)
    }
}

impl From<&str> for ToolOutput {
    fn from(text: &str) -> Self {
        ToolOutput::Text(text.to_string())
    }
}

impl From<BashResult> for ToolOutput {
    fn from(result: BashResult) -> Self {
        ToolOutput::Bash(result)
    }
}

/// Why a tool handler did not produce output.
#[derive(Debug, Clone, PartialEq)]
pub enum ToolError {
    /// A tool-level error the model sees (outcome `succeeded`, `is_error` true).
    Model(Vec<ContentBlock>),
    /// The call failed (outcome `failed`).
    Failed(String),
}

impl ToolError {
    /// A tool-level error with one text block.
    pub fn model(message: impl Into<String>) -> Self {
        ToolError::Model(vec![text(message)])
    }

    pub(crate) fn into_result(self) -> types::ToolResultParams {
        match self {
            ToolError::Model(content) => result(ToolOutcome::Succeeded, true, content, None),
            ToolError::Failed(message) => {
                result(ToolOutcome::Failed, true, vec![text(message)], None)
            }
        }
    }

    pub(crate) fn canceled(reason: &str) -> types::ToolResultParams {
        let message = if reason.is_empty() {
            "canceled".to_string()
        } else {
            format!("canceled: {reason}")
        };
        result(ToolOutcome::Canceled, false, vec![text(message)], None)
    }
}

impl std::fmt::Display for ToolError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            ToolError::Model(_) => f.write_str("tool error"),
            ToolError::Failed(message) => f.write_str(message),
        }
    }
}

impl std::error::Error for ToolError {}

fn result(
    outcome: ToolOutcome,
    is_error: bool,
    content: Vec<ContentBlock>,
    artifacts: Option<Vec<types::ArtifactRef>>,
) -> types::ToolResultParams {
    types::ToolResultParams {
        session_id: String::new(),
        tool_call_id: String::new(),
        outcome,
        is_error,
        content,
        duration_ms: None,
        artifacts,
    }
}

/// The first `limit` bytes of `text`, not splitting a character.
fn truncate(text: &str, limit: usize) -> &str {
    if text.len() <= limit {
        return text;
    }
    let mut end = limit;
    while !text.is_char_boundary(end) {
        end -= 1;
    }
    &text[..end]
}

impl ToolOutput {
    pub(crate) fn into_result(self) -> types::ToolResultParams {
        match self {
            ToolOutput::Text(message) => {
                result(ToolOutcome::Succeeded, false, vec![text(message)], None)
            }
            ToolOutput::Content(content) => result(ToolOutcome::Succeeded, false, content, None),
            ToolOutput::Full {
                content,
                is_error,
                artifacts,
            } => {
                let artifacts = (!artifacts.is_empty()).then_some(artifacts);
                result(ToolOutcome::Succeeded, is_error, content, artifacts)
            }
            ToolOutput::Bash(bash) => {
                let exit = format!("exit_code: {}", bash.exit_code);
                let total = bash.stdout.len() + bash.stderr.len();
                if !bash.truncated && total + exit.len() <= INLINE_RESULT_BYTES {
                    let mut content = Vec::new();
                    if !bash.stdout.is_empty() {
                        content.push(text(bash.stdout));
                    }
                    if !bash.stderr.is_empty() {
                        content.push(text(bash.stderr));
                    }
                    content.push(text(exit));
                    return result(ToolOutcome::Succeeded, false, content, None);
                }
                let content = vec![
                    text(truncate(&bash.stdout, INLINE_RESULT_BYTES / 2)),
                    text(truncate(&bash.stderr, INLINE_RESULT_BYTES / 4)),
                    text(format!(
                        "{exit} (output truncated to fit the result; {total} bytes total)"
                    )),
                ];
                result(ToolOutcome::Succeeded, false, content, None)
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn bash_output_renders_stdout_stderr_and_exit_code() {
        let result = ToolOutput::from(BashResult {
            stdout: "out".into(),
            stderr: "err".into(),
            exit_code: 2,
            truncated: false,
        })
        .into_result();
        let texts: Vec<_> = result
            .content
            .iter()
            .map(|c| c.text.clone().unwrap())
            .collect();
        assert_eq!(texts, ["out", "err", "exit_code: 2"]);
        assert_eq!(result.outcome, ToolOutcome::Succeeded);
    }

    #[test]
    fn long_bash_output_is_cut_on_a_character_boundary() {
        let stdout = "é".repeat(INLINE_RESULT_BYTES);
        let result = ToolOutput::from(BashResult {
            stdout,
            stderr: String::new(),
            exit_code: 0,
            truncated: false,
        })
        .into_result();
        let first = result.content[0].text.clone().unwrap();
        assert!(first.len() <= INLINE_RESULT_BYTES / 2);
        assert!(
            result.content[2]
                .text
                .as_deref()
                .unwrap()
                .contains("output truncated")
        );
    }

    #[test]
    fn errors_map_to_outcomes() {
        assert!(ToolError::model("bad path").into_result().is_error);
        assert_eq!(
            ToolError::Failed("boom".into()).into_result().outcome,
            ToolOutcome::Failed
        );
        assert_eq!(ToolError::canceled("user").outcome, ToolOutcome::Canceled);
    }
}
