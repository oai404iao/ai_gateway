//! Generation-bound, single-owner native observation sessions.

use std::{ffi::c_void, ptr::NonNull, sync::Arc};

use ai_gateway_connector_sdk::{
    ByteSlice, MAX_BODY_BYTES, MAX_METADATA_BYTES, Observation, ObservationInput, ObserverStart,
    STATUS_OK,
    observer_abi::{self, CloseFn, OpenFn, PushFn},
};
use zeroize::Zeroizing;

use crate::{Plugin, PluginError};

#[derive(Clone, Copy)]
pub(super) struct ObserverApi {
    open: OpenFn,
    push: PushFn,
    close: CloseFn,
}

#[cfg(any(target_os = "linux", test))]
unsafe fn read_table(
    table: *const observer_abi::ObserverDescriptor,
) -> Result<ObserverApi, PluginError> {
    if table.is_null() || !table.is_aligned() {
        return Err(PluginError::Abi);
    }
    // The fixed header must match before we can read any function pointer.
    let version = unsafe { std::ptr::addr_of!((*table).abi_version).read() };
    let size = unsafe { std::ptr::addr_of!((*table).struct_size).read() };
    if version != observer_abi::OBSERVER_ABI_VERSION
        || size != size_of::<observer_abi::ObserverDescriptor>() as u32
    {
        return Err(PluginError::Abi);
    }
    let table = unsafe { &*table };
    Ok(ObserverApi {
        open: table.open.ok_or(PluginError::Abi)?,
        push: table.push.ok_or(PluginError::Abi)?,
        close: table.close.ok_or(PluginError::Abi)?,
    })
}

#[cfg(target_os = "linux")]
pub(super) fn load(
    library: &'static libloading::Library,
) -> Result<Option<ObserverApi>, PluginError> {
    type Entry = unsafe extern "C" fn() -> *const observer_abi::ObserverDescriptor;
    let Ok(entry) = (unsafe { library.get::<Entry>(b"ai_gateway_connector_observer_v1\0") }) else {
        return Ok(None);
    };
    unsafe { read_table(entry()).map(Some) }
}

impl Plugin {
    pub fn has_observer(&self) -> bool {
        self.observer.is_some()
    }

    pub fn open_observer(
        self: &Arc<Self>,
        start: &ObserverStart,
    ) -> Result<NativeObserver, PluginError> {
        let api = self.observer.ok_or(PluginError::InvalidCapabilities)?;
        let bytes =
            Zeroizing::new(serde_json::to_vec(start).map_err(|_| PluginError::InvalidInput)?);
        if bytes.len() > MAX_METADATA_BYTES {
            return Err(PluginError::InvalidInput);
        }
        let handle = unsafe { (api.open)(ByteSlice::new(&bytes)) };
        Ok(NativeObserver {
            _generation: Arc::clone(self),
            api,
            handle: Some(NonNull::new(handle).ok_or(PluginError::CallFailed)?),
        })
    }
}

pub struct NativeObserver {
    _generation: Arc<Plugin>,
    api: ObserverApi,
    handle: Option<NonNull<c_void>>,
}

// The ABI requires a movable session. Only exclusive access can call into it.
unsafe impl Send for NativeObserver {}
unsafe impl Sync for NativeObserver {}

impl NativeObserver {
    pub fn push(
        &mut self,
        input: ObservationInput<'_>,
    ) -> Result<Option<Observation>, PluginError> {
        let handle = self.handle.ok_or(PluginError::InvalidInput)?;
        let (kind, bytes) = match input {
            ObservationInput::Bytes(bytes) => (observer_abi::BYTES, bytes),
            ObservationInput::WebSocket(bytes) => (observer_abi::WEBSOCKET, bytes),
            ObservationInput::Eof => (observer_abi::EOF, &[][..]),
        };
        let result = if bytes.len() > MAX_BODY_BYTES {
            Err(PluginError::InvalidInput)
        } else {
            let mut output = ByteSlice {
                ptr: std::ptr::null(),
                len: 0,
            };
            let status = unsafe {
                (self.api.push)(handle.as_ptr(), kind, ByteSlice::new(bytes), &mut output)
            };
            if status == STATUS_OK {
                // Decode while the session still owns the borrowed metadata.
                unsafe { decode(output) }
            } else {
                Err(PluginError::CallFailed)
            }
        };
        if result.is_err() || kind == observer_abi::EOF {
            self.close();
        }
        result
    }

    fn close(&mut self) {
        if let Some(handle) = self.handle.take() {
            unsafe { (self.api.close)(handle.as_ptr()) };
        }
    }
}

impl Drop for NativeObserver {
    fn drop(&mut self) {
        self.close();
    }
}

unsafe fn decode(output: ByteSlice) -> Result<Option<Observation>, PluginError> {
    if output.len == 0 && output.ptr.is_null() {
        return Ok(None);
    }
    if output.len == 0
        || output.len > MAX_METADATA_BYTES as u64
        || output.ptr.is_null()
        || (output.ptr as usize)
            .checked_add(output.len as usize)
            .is_none()
    {
        return Err(PluginError::InvalidOutput);
    }
    let bytes = unsafe { std::slice::from_raw_parts(output.ptr, output.len as usize) };
    let observation: Observation =
        serde_json::from_slice(bytes).map_err(|_| PluginError::InvalidOutput)?;
    if !observation.validate() {
        return Err(PluginError::InvalidOutput);
    }
    Ok(Some(observation))
}

#[cfg(test)]
mod tests {
    use super::*;
    use ai_gateway_connector_sdk::{
        CallOutput, CanonicalUsage, ObservationWire, PluginManifest, ResponseObserver,
        export_observer, free_buffer,
    };
    use std::sync::atomic::{AtomicUsize, Ordering};

    static CLOSED: AtomicUsize = AtomicUsize::new(0);

    struct Fixture(Observation);

    impl ResponseObserver for Fixture {
        fn push(&mut self, input: ObservationInput<'_>) -> Option<&Observation> {
            match input {
                ObservationInput::Bytes(b"panic") => panic!("private provider detail"),
                ObservationInput::Bytes(bytes) => {
                    self.0.usage.as_mut().unwrap().output_tokens += bytes.len() as i64;
                    None
                }
                ObservationInput::WebSocket(_) | ObservationInput::Eof => Some(&self.0),
            }
        }
    }

    impl Drop for Fixture {
        fn drop(&mut self) {
            CLOSED.fetch_add(1, Ordering::SeqCst);
        }
    }

    fn snapshot() -> Observation {
        Observation {
            usage: Some(CanonicalUsage {
                input_tokens: 2,
                cached_input_tokens: 0,
                cache_write_tokens: 0,
                output_tokens: 0,
                reasoning_tokens: 0,
            }),
            ..Observation::default()
        }
    }

    fn factory(start: ObserverStart) -> Option<Box<dyn ResponseObserver>> {
        if start.interface != "test" {
            return None;
        }
        Some(Box::new(Fixture(snapshot())))
    }

    export_observer!(factory);

    #[test]
    fn session_moves_between_threads_and_closes_once_on_eof_panic_or_cancellation() {
        unsafe extern "C" fn unused(
            _: ByteSlice,
            _: ByteSlice,
            _: ByteSlice,
            _: *mut CallOutput,
        ) -> u32 {
            ai_gateway_connector_sdk::STATUS_INVALID
        }
        let manifest = PluginManifest {
            id: "fixture".into(),
            version: "1".into(),
            protocol_version: 4,
            operations: vec!["responses".into()],
            commands: vec!["echo".into()],
        };
        let plugin = Plugin {
            attempt_descriptors: crate::contracts::descriptor_cache(&manifest),
            manifest,
            observer: Some(unsafe { read_table(ai_gateway_connector_observer_v1()).unwrap() }),
            dispatch: unused,
            free_buffer,
            artifact_digest: String::new(),
            generation_id: String::new(),
            settings: None,
        }
        .with_revision(7);
        let mut start = ObserverStart {
            operation: "responses".into(),
            interface: "test".into(),
            wire: ObservationWire::Sse,
            status: 200,
            capture_diagnostics: false,
        };
        assert!(plugin.has_observer());
        let mut complete = plugin.open_observer(&start).unwrap();
        let mut panicking = plugin.open_observer(&start).unwrap();
        let cancelled = plugin.open_observer(&start).unwrap();
        start.interface.clear();
        assert!(plugin.open_observer(&start).is_err());
        drop(plugin);
        assert!(
            complete
                .push(ObservationInput::Bytes(b"part"))
                .unwrap()
                .is_none()
        );
        std::thread::spawn(move || {
            let update = complete.push(ObservationInput::Eof).unwrap().unwrap();
            assert_eq!(update.usage.unwrap().output_tokens, 4);
            assert!(complete.push(ObservationInput::Eof).is_err());
        })
        .join()
        .unwrap();
        assert!(matches!(
            panicking.push(ObservationInput::Bytes(b"panic")),
            Err(PluginError::CallFailed)
        ));
        assert!(panicking.push(ObservationInput::Eof).is_err());
        drop(panicking);
        drop(cancelled);
        assert_eq!(CLOSED.load(Ordering::SeqCst), 3);
    }

    #[test]
    fn rejects_incompatible_tables_and_invalid_output_before_dereferencing() {
        let mut table = unsafe { ai_gateway_connector_observer_v1().read() };
        table.abi_version += 1;
        assert!(unsafe { read_table(&table) }.is_err());
        table.abi_version -= 1;
        table.struct_size -= 1;
        assert!(unsafe { read_table(&table) }.is_err());
        table.struct_size += 1;
        table.push = None;
        assert!(unsafe { read_table(&table) }.is_err());
        let mut invalid = snapshot();
        invalid.usage.as_mut().unwrap().input_tokens = -1;
        let metadata = serde_json::to_vec(&invalid).unwrap();
        for bad in [
            ByteSlice::new(&metadata),
            ByteSlice::new(b"not JSON"),
            ByteSlice {
                ptr: std::ptr::null(),
                len: 1,
            },
            ByteSlice {
                ptr: std::ptr::dangling(),
                len: MAX_METADATA_BYTES as u64 + 1,
            },
        ] {
            assert!(matches!(
                unsafe { decode(bad) },
                Err(PluginError::InvalidOutput)
            ));
        }
    }
}
