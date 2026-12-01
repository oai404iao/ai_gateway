use super::*;

#[derive(Clone, Copy, Debug)]
pub struct PassiveHealthPolicy {
    pub connection_failure_threshold: u32,
    pub cooldown: Duration,
}
impl Default for PassiveHealthPolicy {
    fn default() -> Self {
        Self {
            connection_failure_threshold: 3,
            cooldown: Duration::from_secs(30),
        }
    }
}

pub trait Clock: Send + Sync {
    fn now(&self) -> Duration;
}
pub(super) struct SystemClock(pub(super) Instant);
impl Clock for SystemClock {
    fn now(&self) -> Duration {
        self.0.elapsed()
    }
}

/// Entropy is injectable so weighted selection is deterministic in tests.
pub trait Entropy: Send + Sync {
    fn next_u64(&self) -> u64;
}
pub(super) struct ProcessEntropy(pub(super) std::sync::atomic::AtomicU64);
impl ProcessEntropy {
    pub(super) fn new() -> Self {
        use std::hash::{Hash, Hasher};
        let mut hasher = std::collections::hash_map::DefaultHasher::new();
        Instant::now().hash(&mut hasher);
        Self(std::sync::atomic::AtomicU64::new(hasher.finish()))
    }
}
impl Entropy for ProcessEntropy {
    fn next_u64(&self) -> u64 {
        use std::sync::atomic::Ordering;
        let mut value = self.0.load(Ordering::Relaxed);
        loop {
            let next = value.wrapping_add(0x9e37_79b9_7f4a_7c15);
            match self
                .0
                .compare_exchange_weak(value, next, Ordering::Relaxed, Ordering::Relaxed)
            {
                Ok(_) => {
                    let mut z = next;
                    z = (z ^ (z >> 30)).wrapping_mul(0xbf58_476d_1ce4_e5b9);
                    z = (z ^ (z >> 27)).wrapping_mul(0x94d0_49bb_1331_11eb);
                    return z ^ (z >> 31);
                }
                Err(actual) => value = actual,
            }
        }
    }
}

#[derive(Clone)]
pub struct RoutingRuntime {
    pub(super) inner: Arc<RuntimeInner>,
}

#[derive(Clone, Copy, Debug, Eq, Hash, PartialEq)]
pub(super) enum ChannelCapability {
    UnsupportedProtocol,
    ResponsesWebSocket,
    StandaloneWebSearch,
    Transport(crate::domain::CapabilityTransport),
}

impl ChannelCapability {
    pub(super) fn permits(self, channel: &CompiledChannel) -> bool {
        match self {
            Self::UnsupportedProtocol => false,
            Self::ResponsesWebSocket => {
                channel.supports_websocket()
                    && channel.permits_transport(crate::domain::CapabilityTransport::Websocket)
            }
            Self::StandaloneWebSearch => {
                channel.supports_standalone_web_search()
                    && channel.permits_transport(crate::domain::CapabilityTransport::HttpJson)
            }
            Self::Transport(transport) => channel.permits_transport(transport),
        }
    }

    pub(super) fn for_operation(
        operation: ApiOperation,
        protocol: crate::domain::RequestProtocol,
    ) -> Self {
        use crate::domain::{CapabilityTransport as T, RequestProtocol as P};
        if (protocol == P::WebSocket) != (operation == ApiOperation::ResponsesWebSocket) {
            return Self::UnsupportedProtocol;
        }
        match operation {
            ApiOperation::ResponsesWebSocket => Self::ResponsesWebSocket,
            ApiOperation::StandaloneWebSearch => Self::StandaloneWebSearch,
            ApiOperation::ImagesGeneration => Self::Transport(T::HttpJson),
            ApiOperation::ImagesEdit => Self::Transport(T::Multipart),
            ApiOperation::ChatCompletions | ApiOperation::Responses if protocol == P::Sse => {
                Self::Transport(T::HttpSse)
            }
            ApiOperation::Responses | ApiOperation::ChatCompletions => Self::Transport(T::HttpJson),
        }
    }
}

pub(super) struct RuntimeInner {
    pub(super) policy: Mutex<PassiveHealthPolicy>,
    pub(super) clock: Arc<dyn Clock>,
    pub(super) entropy: Arc<dyn Entropy>,
    pub(super) channel_states:
        [RwLock<HashMap<ChannelIdentity, Arc<ChannelState>>>; CHANNEL_STATE_SHARDS],
    pub(super) active_channels: RwLock<Option<HashSet<ChannelIdentity>>>,
    pub(super) round_robin:
        [Mutex<HashMap<RoundRobinKey, HashMap<RouteCandidateIdentity, i64>>>; ROUND_ROBIN_SHARDS],
    pub(super) affinity: Mutex<AffinityState>,
}
#[derive(Clone, Debug, Eq, Hash, PartialEq)]
pub(super) struct ChannelIdentity {
    pub(super) id: Uuid,
    pub(super) connectivity_fingerprint: Arc<str>,
    pub(super) outbound_network_policy_fingerprint: OutboundNetworkPolicyFingerprint,
}
impl ChannelIdentity {
    pub(super) fn from_channel(channel: &CompiledChannel) -> Self {
        Self {
            id: channel.id(),
            connectivity_fingerprint: Arc::clone(channel.connectivity_fingerprint()),
            outbound_network_policy_fingerprint: channel
                .upstream_policy()
                .outbound_network_policy_fingerprint(),
        }
    }
}
pub(super) struct ChannelState {
    pub(super) in_flight: AtomicU64,
    pub(super) consecutive_connection_failures: AtomicU32,
    pub(super) cooldown_state: AtomicU64,
    pub(super) active: AtomicBool,
}
impl ChannelState {
    pub(super) fn new(active: bool) -> Self {
        Self {
            in_flight: AtomicU64::new(0),
            consecutive_connection_failures: AtomicU32::new(0),
            cooldown_state: AtomicU64::new(0),
            active: AtomicBool::new(active),
        }
    }

    pub(super) fn is_usable(&self, now: Duration) -> bool {
        let cooldown_state = self.cooldown_state.load(Ordering::SeqCst);
        cooldown_state == 0
            || (!half_open_claimed(cooldown_state)
                && decode_millis(cooldown_state) <= duration_millis(now))
    }

    pub(super) fn try_acquire(&self, now: Duration) -> Option<u64> {
        loop {
            let cooldown_state = self.cooldown_state.load(Ordering::SeqCst);
            if cooldown_state == 0 {
                self.in_flight.fetch_add(1, Ordering::SeqCst);
                return Some(0);
            }
            if half_open_claimed(cooldown_state)
                || decode_millis(cooldown_state) > duration_millis(now)
            {
                return None;
            }
            let claimed = cooldown_state | HALF_OPEN_CLAIM;
            if self
                .cooldown_state
                .compare_exchange(cooldown_state, claimed, Ordering::SeqCst, Ordering::SeqCst)
                .is_ok()
            {
                self.in_flight.fetch_add(1, Ordering::SeqCst);
                return Some(claimed);
            }
        }
    }

    pub(super) fn release(&self) -> u64 {
        self.in_flight
            .fetch_sub(1, Ordering::SeqCst)
            .saturating_sub(1)
    }

    pub(super) fn connection_failed(&self, threshold: u32, cooldown_until: Duration) {
        let failures = self
            .consecutive_connection_failures
            .fetch_update(Ordering::SeqCst, Ordering::SeqCst, |current| {
                Some(current.saturating_add(1))
            })
            .unwrap_or(u32::MAX)
            .saturating_add(1);
        if failures >= threshold {
            self.cooldown_state
                .store(encode_millis(cooldown_until), Ordering::SeqCst);
        }
    }

    pub(super) fn response_headers_received(&self) {
        self.consecutive_connection_failures
            .store(0, Ordering::SeqCst);
        self.cooldown_state.store(0, Ordering::SeqCst);
    }

    pub(super) fn probe_failed(&self, half_open_claim: u64, cooldown_until: Duration) {
        if half_open_claim != 0 {
            let _ = self.cooldown_state.compare_exchange(
                half_open_claim,
                encode_millis(cooldown_until),
                Ordering::SeqCst,
                Ordering::SeqCst,
            );
        }
    }

    pub(super) fn snapshot(&self, now: Duration) -> ChannelHealthSnapshot {
        let cooldown_state = self.cooldown_state.load(Ordering::SeqCst);
        ChannelHealthSnapshot {
            in_flight: self.in_flight.load(Ordering::SeqCst),
            consecutive_connection_failures: self
                .consecutive_connection_failures
                .load(Ordering::SeqCst),
            cooling_down: cooldown_state != 0
                && decode_millis(cooldown_state) > duration_millis(now),
            half_open_probe: half_open_claimed(cooldown_state),
        }
    }
}

pub(super) const ROUND_ROBIN_SHARDS: usize = 64;
pub(super) const CHANNEL_STATE_SHARDS: usize = 64;
pub(super) const HALF_OPEN_CLAIM: u64 = 1_u64 << 63;
pub(super) const COOLDOWN_MILLIS_MASK: u64 = HALF_OPEN_CLAIM - 1;

pub(super) fn duration_millis(value: Duration) -> u64 {
    u64::try_from(value.as_millis())
        .unwrap_or(COOLDOWN_MILLIS_MASK - 1)
        .min(COOLDOWN_MILLIS_MASK - 1)
}

pub(super) fn encode_millis(value: Duration) -> u64 {
    duration_millis(value).saturating_add(1)
}

pub(super) fn decode_millis(value: u64) -> u64 {
    (value & COOLDOWN_MILLIS_MASK).saturating_sub(1)
}

pub(super) fn half_open_claimed(value: u64) -> bool {
    value & HALF_OPEN_CLAIM != 0
}
#[derive(Clone, Debug, Eq, Hash, PartialEq)]
pub(super) struct RoundRobinKey {
    pub(super) rule_id: Uuid,
    pub(super) priority: i32,
    pub(super) tier_fingerprint: [u8; 32],
    pub(super) routing_scope_fingerprint: [u8; 32],
    pub(super) capability: ChannelCapability,
}

/// A matched and hashed request-side session-affinity rule. Raw extracted
/// values never leave the proxy request stack.
#[derive(Clone, Debug)]
pub struct SessionAffinityMatch {
    pub(super) rule_name: Arc<str>,
    pub(super) rule_fingerprint: [u8; 32],
    pub(super) session_hash: [u8; 32],
    pub(super) ttl: Duration,
}

impl SessionAffinityMatch {
    #[must_use]
    pub fn new(
        rule_name: Arc<str>,
        rule_fingerprint: [u8; 32],
        session_hash: [u8; 32],
        ttl: Duration,
    ) -> Self {
        Self {
            rule_name,
            rule_fingerprint,
            session_hash,
            ttl,
        }
    }

    #[must_use]
    pub(crate) const fn session_hash(&self) -> [u8; 32] {
        self.session_hash
    }
}

#[derive(Clone, Debug)]
pub struct SessionAffinitySelection {
    pub(super) rule_name: Arc<str>,
    pub(super) cache_hit: bool,
}

impl SessionAffinitySelection {
    #[must_use]
    pub fn rule_name(&self) -> &str {
        &self.rule_name
    }

    #[must_use]
    pub const fn cache_hit(&self) -> bool {
        self.cache_hit
    }
}

#[derive(Clone, Copy, Debug, Eq, Hash, PartialEq)]
pub(super) struct AffinityCacheKey {
    pub(super) rule_fingerprint: [u8; 32],
    pub(super) api_key_id: Uuid,
    pub(super) model_rule_id: Uuid,
    pub(super) session_hash: [u8; 32],
}

#[derive(Clone, Debug, Eq, Hash, PartialEq)]
pub(super) struct RouteCandidateIdentity {
    pub(super) channel_id: Uuid,
    pub(super) upstream_model: Arc<str>,
}

impl RouteCandidateIdentity {
    pub(super) fn from_candidate(candidate: &crate::domain::CompiledCandidate) -> Self {
        Self {
            channel_id: candidate.channel().id(),
            upstream_model: Arc::clone(candidate.upstream_model()),
        }
    }

    pub(super) fn matches(&self, candidate: &crate::domain::CompiledCandidate) -> bool {
        self.channel_id == candidate.channel().id()
            && self.upstream_model.as_ref() == candidate.upstream_model().as_ref()
    }
}

#[derive(Clone, Debug)]
pub(super) struct AffinityEntry {
    pub(super) candidate: RouteCandidateIdentity,
    pub(super) expires_at: Duration,
    pub(super) generation: u64,
}

#[derive(Default)]
pub(super) struct AffinityState {
    pub(super) enabled: bool,
    pub(super) max_entries: usize,
    pub(super) active_rules: HashMap<[u8; 32], Arc<str>>,
    pub(super) entries: HashMap<AffinityCacheKey, AffinityEntry>,
    pub(super) recency: VecDeque<(AffinityCacheKey, u64)>,
    pub(super) next_generation: u64,
}

pub(super) struct PreparedAffinity {
    pub(super) key: AffinityCacheKey,
    pub(super) rule_name: Arc<str>,
    pub(super) ttl: Duration,
    pub(super) preferred_candidate: Option<RouteCandidateIdentity>,
}

pub(super) struct AffinityBinding {
    pub(super) key: AffinityCacheKey,
    pub(super) ttl: Duration,
    pub(super) candidate: RouteCandidateIdentity,
    pub(super) cache_hit: bool,
}

#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub struct ChannelHealthSnapshot {
    pub in_flight: u64,
    pub consecutive_connection_failures: u32,
    pub cooling_down: bool,
    pub half_open_probe: bool,
}

#[derive(Clone, Copy, Debug, Default, Eq, PartialEq)]
pub struct RoutingPressureSnapshot {
    pub tracked_channels: u64,
    pub in_flight_requests: u64,
    pub cooling_down_channels: u64,
    pub half_open_channels: u64,
    pub session_affinity_entries: u64,
}

#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub struct SessionAffinityRuleCacheSnapshot {
    pub name: String,
    pub entries: u64,
}

#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub struct SessionAffinityCacheSnapshot {
    pub enabled: bool,
    pub max_entries: u64,
    pub total_entries: u64,
    pub rules: Vec<SessionAffinityRuleCacheSnapshot>,
}

#[derive(Clone, Debug, Eq, PartialEq, Serialize)]
pub struct SessionAffinityCacheClearResult {
    pub cleared_entries: u64,
    pub cache: SessionAffinityCacheSnapshot,
}
