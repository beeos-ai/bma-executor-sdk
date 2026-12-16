//! An environment executor that serves the bash tool.
//!
//! BMA_ENVIRONMENT_ID=env_... BMA_ENVIRONMENT_KEY=... cargo run --example bash_executor

use bma_executor_sdk::{BashResult, ExecutorClient, ToolError, ToolOutput, tool, types};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = ExecutorClient::builder(types::ExecutorInfo {
        name: "rust-bash-executor".into(),
        os: std::env::consts::OS.into(),
        arch: std::env::consts::ARCH.into(),
        version: "0.1.0".into(),
        labels: None,
    })
    .environment(
        std::env::var("BMA_ENVIRONMENT_ID")?,
        std::env::var("BMA_ENVIRONMENT_KEY")?,
    )
    .build()?;

    client.handle_tool::<tool::Bash, _, _>(|input, _context| async move {
        let mut command = tokio::process::Command::new("bash");
        command.arg("-lc").arg(&input.command).kill_on_drop(true);
        if let Some(cwd) = &input.cwd {
            command.current_dir(cwd);
        }
        let output = command
            .output()
            .await
            .map_err(|err| ToolError::Failed(err.to_string()))?;
        Ok(ToolOutput::from(BashResult {
            stdout: String::from_utf8_lossy(&output.stdout).into_owned(),
            stderr: String::from_utf8_lossy(&output.stderr).into_owned(),
            exit_code: output.status.code().unwrap_or(-1),
            truncated: false,
        }))
    });

    let registered = client.start().await?;
    println!("registered as {}", registered.executor_id);
    tokio::select! {
        closed = client.wait_closed() => closed?,
        _ = tokio::signal::ctrl_c() => client.stop("interrupted"),
    }
    Ok(())
}
