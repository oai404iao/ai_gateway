//! Bounded asynchronous writer and admin reader for zero-redaction request
//! diagnostics and hot-toggleable raw upstream response capture.

use std::{
    collections::VecDeque,
    io,
    path::{Path, PathBuf},
    sync::Arc,
    time::{Duration, SystemTime},
};

use base64::{Engine as _, engine::general_purpose::STANDARD as BASE64_STANDARD};
use chrono::{DateTime, NaiveDate, Utc};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use tokio::{
    fs,
    io::AsyncWriteExt,
    sync::{mpsc, watch},
    task::JoinHandle,
};
use uuid::Uuid;

use crate::runtime_config::{DiagnosticsFileConfig, RuntimeConfig};

const CLEANUP_INTERVAL: Duration = Duration::from_secs(10 * 60);

#[derive(Clone, Copy, Debug, Eq, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum DiagnosticTriggerKind {
    CompletedUpstreamCapture,
    SucceededWithoutUsage,
    UsageClamped,
    UpstreamHttpError,
    StreamTerminalError,
    PluginOrPolicyError,
    OversizedSseFrame,
}

impl DiagnosticTriggerKind {
    #[must_use]
    pub const fn as_str(self) -> &'static str {
        match self {
            Self::CompletedUpstreamCapture => "completed_upstream_capture",
            Self::SucceededWithoutUsage => "succeeded_without_usage",
            Self::UsageClamped => "usage_clamped",
            Self::UpstreamHttpError => "upstream_http_error",
            Self::StreamTerminalError => "stream_terminal_error",
            Self::PluginOrPolicyError => "plugin_or_policy_error",
            Self::OversizedSseFrame => "oversized_sse_frame",
        }
    }
}

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct DiagnosticRecord {
    pub request_id: Uuid,
    pub captured_at: DateTime<Utc>,
    pub trigger_kind: DiagnosticTriggerKind,
    pub client_model: String,
    pub upstream_model: Option<String>,
    pub api_operation: String,
    pub request_protocol: String,
    pub outcome: String,
    pub upstream_status: Option<u16>,
    pub upstream_headers: Vec<(String, String)>,
    pub upstream_body: Option<String>,
    pub upstream_body_encoding: String,
    pub upstream_body_bytes: u64,
    pub upstream_body_truncated: bool,
    pub terminal_frame: Option<String>,
    pub stream_tail: Option<String>,
    pub usage_diagnostic: Option<Value>,
    pub request_body: Option<String>,
}

/// Bounded response body buffer that stops copying once `limit` bytes are
/// stored while continuing to count total observed bytes.
#[derive(Clone, Debug)]
pub(crate) struct BoundedBodyCapture {
    bytes: Vec<u8>,
    limit: usize,
    total_bytes: u64,
    truncated: bool,
}

impl BoundedBodyCapture {
    #[must_use]
    pub(crate) fn new(limit: usize) -> Self {
        Self {
            bytes: Vec::new(),
            limit,
            total_bytes: 0,
            truncated: false,
        }
    }

    pub(crate) fn push(&mut self, chunk: &[u8]) {
        self.total_bytes = self.total_bytes.saturating_add(chunk.len() as u64);
        if self.bytes.len() >= self.limit {
            if !chunk.is_empty() {
                self.truncated = true;
            }
            return;
        }
        let remaining = self.limit.saturating_sub(self.bytes.len());
        let copied = remaining.min(chunk.len());
        self.bytes.extend_from_slice(&chunk[..copied]);
        if copied < chunk.len() {
            self.truncated = true;
        }
    }

    #[must_use]
    pub(crate) fn into_encoded(self) -> (Option<String>, String, u64, bool) {
        if self.bytes.is_empty() {
            return (None, "utf8".to_owned(), self.total_bytes, self.truncated);
        }
        match String::from_utf8(self.bytes) {
            Ok(text) => (
                Some(text),
                "utf8".to_owned(),
                self.total_bytes,
                self.truncated,
            ),
            Err(error) => {
                let encoded = BASE64_STANDARD.encode(error.into_bytes());
                (
                    Some(encoded),
                    "base64".to_owned(),
                    self.total_bytes,
                    self.truncated,
                )
            }
        }
    }
}

/// Fixed-capacity ring buffer retaining the trailing bytes of an SSE stream.
#[derive(Clone, Debug)]
pub(crate) struct StreamTailBuffer {
    bytes: VecDeque<u8>,
    limit: usize,
}

impl StreamTailBuffer {
    #[must_use]
    pub(crate) fn new(limit: usize) -> Self {
        Self {
            bytes: VecDeque::new(),
            limit,
        }
    }

    pub(crate) fn push(&mut self, chunk: &[u8]) {
        if self.limit == 0 || chunk.is_empty() {
            return;
        }
        if chunk.len() >= self.limit {
            self.bytes.clear();
            let start = chunk.len() - self.limit;
            self.bytes.extend(&chunk[start..]);
            return;
        }
        let overflow = self
            .bytes
            .len()
            .saturating_add(chunk.len())
            .saturating_sub(self.limit);
        if overflow > 0 {
            self.bytes.drain(..overflow);
        }
        self.bytes.extend(chunk);
    }

    #[must_use]
    pub(crate) fn into_string(self) -> Option<String> {
        if self.bytes.is_empty() {
            return None;
        }
        let contiguous: Vec<u8> = self.bytes.into_iter().collect();
        Some(String::from_utf8_lossy(&contiguous).into_owned())
    }
}

#[derive(Clone)]
pub struct DiagnosticsRecorder {
    inner: Option<Arc<DiagnosticsInner>>,
}

struct DiagnosticsInner {
    directory: PathBuf,
    sender: mpsc::Sender<DiagnosticRecord>,
}

pub struct DiagnosticsWorker {
    shutdown: watch::Sender<bool>,
    handle: JoinHandle<()>,
}

impl DiagnosticsWorker {
    pub async fn shutdown(self) {
        let _ = self.shutdown.send(true);
        let _ = self.handle.await;
    }
}

impl DiagnosticsRecorder {
    #[must_use]
    pub const fn disabled() -> Self {
        Self { inner: None }
    }

    #[must_use]
    pub fn start(
        config: &DiagnosticsFileConfig,
        runtime: Arc<RuntimeConfig>,
    ) -> (Self, Option<DiagnosticsWorker>) {
        let Some(directory) = config.directory.clone() else {
            return (Self::disabled(), None);
        };
        let capacity = config.queue_capacity.max(1);
        let (sender, mut receiver) = mpsc::channel::<DiagnosticRecord>(capacity);
        let (shutdown_tx, mut shutdown_rx) = watch::channel(false);
        let writer_dir = directory.clone();
        let max_total_bytes = config.max_total_bytes;

        let handle = tokio::spawn(async move {
            let mut cleanup_interval = tokio::time::interval(CLEANUP_INTERVAL);
            cleanup_interval.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
            loop {
                tokio::select! {
                    biased;
                    maybe_record = receiver.recv() => {
                        let Some(record) = maybe_record else {
                            break;
                        };
                        if let Err(error) = write_record_atomic(&writer_dir, &record).await {
                            tracing::warn!(
                                request_id = %record.request_id,
                                trigger_kind = record.trigger_kind.as_str(),
                                %error,
                                "failed to persist diagnostic record"
                            );
                        }
                    }
                    _ = cleanup_interval.tick() => {
                        let retention_days = runtime.snapshot().system_settings().diagnostics().retention_days();
                        if let Err(error) = run_cleanup(
                            &writer_dir,
                            retention_days,
                            max_total_bytes,
                            Utc::now().date_naive(),
                        )
                        .await
                        {
                            tracing::warn!(%error, "diagnostics retention cleanup failed");
                        }
                    }
                    changed = shutdown_rx.changed() => {
                        if changed.is_err() || *shutdown_rx.borrow() {
                            break;
                        }
                    }
                }
            }
            // Drain any records already queued before exiting.
            receiver.close();
            while let Some(record) = receiver.recv().await {
                if let Err(error) = write_record_atomic(&writer_dir, &record).await {
                    tracing::warn!(
                        request_id = %record.request_id,
                        trigger_kind = record.trigger_kind.as_str(),
                        %error,
                        "failed to persist diagnostic record during shutdown drain"
                    );
                }
            }
        });

        let recorder = Self {
            inner: Some(Arc::new(DiagnosticsInner { directory, sender })),
        };
        (
            recorder,
            Some(DiagnosticsWorker {
                shutdown: shutdown_tx,
                handle,
            }),
        )
    }

    #[must_use]
    pub fn is_enabled(&self) -> bool {
        self.inner.is_some()
    }

    pub fn try_record(&self, record: DiagnosticRecord) {
        let Some(inner) = &self.inner else {
            return;
        };
        if let Err(error) = inner.sender.try_send(record) {
            let record = match error {
                mpsc::error::TrySendError::Full(record)
                | mpsc::error::TrySendError::Closed(record) => record,
            };
            tracing::warn!(
                request_id = %record.request_id,
                trigger_kind = record.trigger_kind.as_str(),
                "dropping diagnostic record because the bounded writer queue is full or closed"
            );
        }
    }

    /// Locates `<directory>/YYYY-MM-DD/<request_id>.json` across valid date
    /// subdirectories (newest first). Strict `Uuid` typing and `YYYY-MM-DD`
    /// directory validation prevent path traversal.
    pub async fn read_record(&self, request_id: Uuid) -> io::Result<Option<Value>> {
        let Some(inner) = &self.inner else {
            return Ok(None);
        };
        read_record_from_dir(&inner.directory, request_id).await
    }
}

pub async fn read_record_from_dir(directory: &Path, request_id: Uuid) -> io::Result<Option<Value>> {
    let mut entries = match fs::read_dir(directory).await {
        Ok(entries) => entries,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(None),
        Err(error) => return Err(error),
    };
    let mut date_dirs = Vec::new();
    while let Some(entry) = entries.next_entry().await? {
        let file_name = entry.file_name();
        let Some(name) = file_name.to_str() else {
            continue;
        };
        if is_valid_date_dir_name(name) && entry.file_type().await?.is_dir() {
            date_dirs.push(name.to_owned());
        }
    }
    // Check newest dates first.
    date_dirs.sort_unstable_by(|left, right| right.cmp(left));
    let target_name = format!("{request_id}.json");
    for date_dir in date_dirs {
        let candidate = directory.join(&date_dir).join(&target_name);
        match fs::read(&candidate).await {
            Ok(bytes) => {
                let value = serde_json::from_slice::<Value>(&bytes).map_err(|error| {
                    io::Error::new(io::ErrorKind::InvalidData, error.to_string())
                })?;
                return Ok(Some(value));
            }
            Err(error) if error.kind() == io::ErrorKind::NotFound => continue,
            Err(error) => return Err(error),
        }
    }
    Ok(None)
}

pub async fn write_record_atomic(
    directory: &Path,
    record: &DiagnosticRecord,
) -> io::Result<PathBuf> {
    let date_dir = directory.join(record.captured_at.format("%Y-%m-%d").to_string());
    fs::create_dir_all(&date_dir).await?;
    let final_path = date_dir.join(format!("{}.json", record.request_id));
    let temp_path = date_dir.join(format!(".{}.{}.tmp", record.request_id, Uuid::new_v4()));
    let payload = serde_json::to_vec(record)
        .map_err(|error| io::Error::new(io::ErrorKind::InvalidData, error.to_string()))?;

    let mut file = fs::File::create(&temp_path).await?;
    if let Err(error) = file.write_all(&payload).await {
        let _ = fs::remove_file(&temp_path).await;
        return Err(error);
    }
    if let Err(error) = file.flush().await {
        let _ = fs::remove_file(&temp_path).await;
        return Err(error);
    }
    drop(file);
    if let Err(error) = fs::rename(&temp_path, &final_path).await {
        let _ = fs::remove_file(&temp_path).await;
        return Err(error);
    }
    Ok(final_path)
}

pub async fn run_cleanup(
    directory: &Path,
    retention_days: u32,
    max_total_bytes: u64,
    today: NaiveDate,
) -> io::Result<()> {
    let mut entries = match fs::read_dir(directory).await {
        Ok(entries) => entries,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(()),
        Err(error) => return Err(error),
    };
    let cutoff = today - chrono::Duration::days(i64::from(retention_days));
    let mut active_dirs = Vec::new();
    while let Some(entry) = entries.next_entry().await? {
        let file_name = entry.file_name();
        let Some(name) = file_name.to_str() else {
            continue;
        };
        let Some(date) = parse_date_dir_name(name) else {
            continue;
        };
        if !entry.file_type().await?.is_dir() {
            continue;
        }
        let path = entry.path();
        if date < cutoff {
            let _ = fs::remove_dir_all(&path).await;
        } else {
            active_dirs.push((name.to_owned(), path));
        }
    }

    let mut files: Vec<(String, SystemTime, PathBuf, u64)> = Vec::new();
    let mut total_bytes: u64 = 0;
    for (dir_name, dir_path) in &active_dirs {
        let Ok(mut dir_entries) = fs::read_dir(dir_path).await else {
            continue;
        };
        while let Some(entry) = dir_entries.next_entry().await? {
            let path = entry.path();
            let Ok(meta) = entry.metadata().await else {
                continue;
            };
            if !meta.is_file() {
                continue;
            }
            let size = meta.len();
            total_bytes = total_bytes.saturating_add(size);
            let modified = meta.modified().unwrap_or(SystemTime::UNIX_EPOCH);
            files.push((dir_name.clone(), modified, path, size));
        }
    }

    if total_bytes > max_total_bytes {
        files.sort_unstable_by(|left, right| {
            left.0
                .cmp(&right.0)
                .then_with(|| left.1.cmp(&right.1))
                .then_with(|| left.2.cmp(&right.2))
        });
        for (_, _, path, size) in files {
            if total_bytes <= max_total_bytes {
                break;
            }
            if fs::remove_file(&path).await.is_ok() {
                total_bytes = total_bytes.saturating_sub(size);
            }
        }
        // Remove empty non-today directories left behind after trimming.
        let today_name = today.format("%Y-%m-%d").to_string();
        for (dir_name, dir_path) in active_dirs {
            if dir_name != today_name {
                let _ = fs::remove_dir(&dir_path).await;
            }
        }
    }
    Ok(())
}

fn is_valid_date_dir_name(name: &str) -> bool {
    parse_date_dir_name(name).is_some()
}

fn parse_date_dir_name(name: &str) -> Option<NaiveDate> {
    if name.len() != 10 {
        return None;
    }
    NaiveDate::parse_from_str(name, "%Y-%m-%d").ok()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{
        domain::{CompiledRuntimeConfig, DiagnosticsSettings, SystemRuntimeSettings},
        runtime_config::compile_control_plane_with_system_settings,
    };

    fn sample_record(
        request_id: Uuid,
        captured_at: DateTime<Utc>,
        body: Option<String>,
    ) -> DiagnosticRecord {
        DiagnosticRecord {
            request_id,
            captured_at,
            trigger_kind: DiagnosticTriggerKind::CompletedUpstreamCapture,
            client_model: "gpt-5".to_owned(),
            upstream_model: Some("gpt-5".to_owned()),
            api_operation: "responses".to_owned(),
            request_protocol: "http_sse".to_owned(),
            outcome: "succeeded".to_owned(),
            upstream_status: Some(200),
            upstream_headers: vec![("content-type".to_owned(), "text/event-stream".to_owned())],
            upstream_body: body,
            upstream_body_encoding: "utf8".to_owned(),
            upstream_body_bytes: 12,
            upstream_body_truncated: false,
            terminal_frame: None,
            stream_tail: None,
            usage_diagnostic: None,
            request_body: None,
        }
    }

    #[test]
    fn bounded_body_capture_truncates_and_encodes_binary_as_base64() {
        let mut utf8 = BoundedBodyCapture::new(5);
        utf8.push(b"hello");
        utf8.push(b" world");
        let (body, encoding, total, truncated) = utf8.into_encoded();
        assert_eq!(body.as_deref(), Some("hello"));
        assert_eq!(encoding, "utf8");
        assert_eq!(total, 11);
        assert!(truncated);

        let mut binary = BoundedBodyCapture::new(8);
        binary.push(&[0xff, 0xfe, 0x00, 0x01]);
        let (body, encoding, total, truncated) = binary.into_encoded();
        assert_eq!(encoding, "base64");
        assert_eq!(body.as_deref(), Some("//4AAQ=="));
        assert_eq!(total, 4);
        assert!(!truncated);
    }

    #[test]
    fn stream_tail_buffer_keeps_only_trailing_bytes() {
        let mut tail = StreamTailBuffer::new(6);
        tail.push(b"abcd");
        tail.push(b"efgh");
        assert_eq!(tail.into_string().as_deref(), Some("cdefgh"));

        let mut tail = StreamTailBuffer::new(4);
        tail.push(b"0123456789");
        assert_eq!(tail.into_string().as_deref(), Some("6789"));
    }

    #[tokio::test]
    async fn worker_reads_retention_at_cleanup_after_snapshot_replacement() {
        let temp = tempfile::tempdir().unwrap();
        let config = DiagnosticsFileConfig {
            directory: Some(temp.path().to_path_buf()),
            queue_capacity: 16,
            max_total_bytes: 1024 * 1024,
        };
        let old_date = Utc::now().date_naive() - chrono::Duration::days(3);
        let old_dir = temp.path().join(old_date.to_string());
        fs::create_dir(&old_dir).await.unwrap();
        let runtime = Arc::new(RuntimeConfig::new(CompiledRuntimeConfig::empty()));
        let next = compile_control_plane_with_system_settings(
            Default::default(),
            SystemRuntimeSettings::default()
                .with_diagnostics(DiagnosticsSettings::default().with_retention_days(1)),
        )
        .unwrap();

        // Publish before yielding to the worker's first tick on this single-threaded runtime.
        let (_recorder, worker) = DiagnosticsRecorder::start(&config, runtime.clone());
        runtime.replace_snapshot(Arc::new(next));
        tokio::time::timeout(Duration::from_secs(5), async {
            while fs::try_exists(&old_dir).await.unwrap() {
                tokio::time::sleep(Duration::from_millis(10)).await;
            }
        })
        .await
        .unwrap();
        worker.unwrap().shutdown().await;
    }

    #[tokio::test]
    async fn atomic_write_read_and_retention_cleanup_work() {
        let temp = tempfile::tempdir().unwrap();
        let config = DiagnosticsFileConfig {
            directory: Some(temp.path().to_path_buf()),
            queue_capacity: 16,
            max_total_bytes: 1024 * 1024,
        };
        let runtime = Arc::new(RuntimeConfig::new(CompiledRuntimeConfig::empty()));
        let (recorder, worker) = DiagnosticsRecorder::start(&config, runtime);
        let id = Uuid::new_v4();
        let record = sample_record(id, Utc::now(), Some("raw-body".to_owned()));
        recorder.try_record(record);
        worker.unwrap().shutdown().await;

        let loaded = recorder
            .read_record(id)
            .await
            .unwrap()
            .expect("record persisted");
        assert_eq!(loaded["request_id"], id.to_string());
        assert_eq!(loaded["trigger_kind"], "completed_upstream_capture");
        assert_eq!(loaded["upstream_body"], "raw-body");
        assert!(
            recorder
                .read_record(Uuid::new_v4())
                .await
                .unwrap()
                .is_none()
        );

        // Add an expired directory and verify retention removes it.
        let old_id = Uuid::new_v4();
        let old_date = DateTime::parse_from_rfc3339("2020-01-01T00:00:00Z")
            .unwrap()
            .with_timezone(&Utc);
        write_record_atomic(
            temp.path(),
            &sample_record(old_id, old_date, Some("old".to_owned())),
        )
        .await
        .unwrap();
        assert!(temp.path().join("2020-01-01").exists());

        run_cleanup(temp.path(), 7, 1024 * 1024, Utc::now().date_naive())
            .await
            .unwrap();
        assert!(!temp.path().join("2020-01-01").exists());
        assert!(recorder.read_record(id).await.unwrap().is_some());

        // Enforce tight max_total_bytes to verify oldest-first trimming.
        run_cleanup(temp.path(), 7, 10, Utc::now().date_naive())
            .await
            .unwrap();
        assert!(recorder.read_record(id).await.unwrap().is_none());
    }
}
