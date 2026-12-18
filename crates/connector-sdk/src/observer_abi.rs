//! Optional, stateful observation ABI. One handle belongs to one upstream attempt.

use std::{ffi::c_void, io, ptr};

use zeroize::{Zeroize, Zeroizing};

use crate::{
    ByteSlice, MAX_BODY_BYTES, MAX_METADATA_BYTES, ObservationInput, ObserverStart,
    ResponseObserver, STATUS_INVALID, STATUS_OK, STATUS_PANIC, borrowed, catch_plugin_panic,
};

pub const OBSERVER_ABI_VERSION: u32 = 1;
pub const BYTES: u32 = 0;
pub const WEBSOCKET: u32 = 1;
pub const EOF: u32 = 2;

pub type OpenFn = unsafe extern "C" fn(ByteSlice) -> *mut c_void;
pub type PushFn = unsafe extern "C" fn(*mut c_void, u32, ByteSlice, *mut ByteSlice) -> u32;
pub type CloseFn = unsafe extern "C" fn(*mut c_void);

/// `open` takes JSON and returns null on failure. The host may move a handle
/// between threads but must serialize calls and close it exactly once. After
/// EOF or failure only close is legal. Inputs are borrowed for one call. A
/// successful push returns either null/0 or JSON borrowed until push or close.
#[repr(C)]
pub struct ObserverDescriptor {
    pub abi_version: u32,
    pub struct_size: u32,
    pub open: Option<OpenFn>,
    pub push: Option<PushFn>,
    pub close: Option<CloseFn>,
}

impl ObserverDescriptor {
    #[doc(hidden)]
    pub const fn new(open: OpenFn) -> Self {
        Self {
            abi_version: OBSERVER_ABI_VERSION,
            struct_size: size_of::<Self>() as u32,
            open: Some(open),
            push: Some(push),
            close: Some(close),
        }
    }
}

struct Session {
    observer: Box<dyn ResponseObserver>,
    output: Zeroizing<Vec<u8>>,
}

#[doc(hidden)]
/// # Safety
/// `start` must be readable for its declared length until this call returns.
pub unsafe fn open_adapter(
    start: ByteSlice,
    factory: fn(ObserverStart) -> Option<Box<dyn ResponseObserver>>,
) -> *mut c_void {
    catch_plugin_panic(|| {
        let start = unsafe { borrowed(start, MAX_METADATA_BYTES) }.ok()?;
        let observer = factory(serde_json::from_slice(start).ok()?)?;
        Some(
            Box::into_raw(Box::new(Session {
                observer,
                output: Zeroizing::default(),
            }))
            .cast(),
        )
    })
    .flatten()
    .unwrap_or(ptr::null_mut())
}

struct BoundedOutput<'a>(&'a mut Vec<u8>);

impl io::Write for BoundedOutput<'_> {
    fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
        if bytes.len() > MAX_METADATA_BYTES - self.0.len() {
            return Err(io::Error::other("observation exceeds metadata limit"));
        }
        self.0.extend_from_slice(bytes);
        Ok(bytes.len())
    }

    fn flush(&mut self) -> io::Result<()> {
        Ok(())
    }
}

unsafe extern "C" fn push(
    handle: *mut c_void,
    kind: u32,
    input: ByteSlice,
    output: *mut ByteSlice,
) -> u32 {
    if handle.is_null() || output.is_null() {
        return STATUS_INVALID;
    }
    unsafe {
        output.write(ByteSlice {
            ptr: ptr::null(),
            len: 0,
        })
    };
    catch_plugin_panic(|| {
        let Ok(bytes) = (unsafe { borrowed(input, MAX_BODY_BYTES) }) else {
            return STATUS_INVALID;
        };
        let input = match kind {
            BYTES => ObservationInput::Bytes(bytes),
            WEBSOCKET => ObservationInput::WebSocket(bytes),
            EOF if bytes.is_empty() => ObservationInput::Eof,
            _ => return STATUS_INVALID,
        };
        let session = unsafe { &mut *handle.cast::<Session>() };
        let Some(update) = session.observer.push(input) else {
            return STATUS_OK;
        };
        session.output.as_mut_slice().zeroize();
        session.output.clear();
        if !update.validate()
            || serde_json::to_writer(BoundedOutput(&mut session.output), update).is_err()
        {
            return STATUS_INVALID;
        }
        unsafe { output.write(ByteSlice::new(&session.output)) };
        STATUS_OK
    })
    .unwrap_or(STATUS_PANIC)
}

unsafe extern "C" fn close(handle: *mut c_void) {
    if !handle.is_null() {
        catch_plugin_panic(|| drop(unsafe { Box::from_raw(handle.cast::<Session>()) }));
    }
}

/// Export a native observer factory alongside [`crate::export_plugin!`].
#[macro_export]
macro_rules! export_observer {
    ($factory:path) => {
        #[unsafe(no_mangle)]
        pub extern "C" fn ai_gateway_connector_observer_v1()
        -> *const $crate::observer_abi::ObserverDescriptor {
            unsafe extern "C" fn open(start: $crate::ByteSlice) -> *mut std::ffi::c_void {
                unsafe { $crate::observer_abi::open_adapter(start, $factory) }
            }
            static OBSERVER: $crate::observer_abi::ObserverDescriptor =
                $crate::observer_abi::ObserverDescriptor::new(open);
            &OBSERVER
        }
    };
}
