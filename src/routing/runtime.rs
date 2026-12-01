use super::*;

impl RoutingRuntime {
    #[must_use]
    pub fn new(policy: PassiveHealthPolicy) -> Self {
        Self::with_seams(
            policy,
            Arc::new(SystemClock(Instant::now())),
            Arc::new(ProcessEntropy::new()),
        )
    }
    #[must_use]
    pub fn with_seams(
        policy: PassiveHealthPolicy,
        clock: Arc<dyn Clock>,
        entropy: Arc<dyn Entropy>,
    ) -> Self {
        assert!(
            policy.connection_failure_threshold > 0,
            "connection failure threshold must be positive"
        );
        assert!(
            !policy.cooldown.is_zero(),
            "passive health cooldown must be positive"
        );
        Self {
            inner: Arc::new(RuntimeInner {
                policy: Mutex::new(policy),
                clock,
                entropy,
                channel_states: std::array::from_fn(|_| RwLock::new(HashMap::new())),
                active_channels: RwLock::new(None),
                round_robin: std::array::from_fn(|_| Mutex::new(HashMap::new())),
                affinity: Mutex::new(AffinityState::default()),
            }),
        }
    }
    #[must_use]
    pub fn health(&self, channel: &CompiledChannel) -> ChannelHealthSnapshot {
        let now = self.inner.clock.now();
        channel_state(&self.inner, &ChannelIdentity::from_channel(channel)).map_or(
            ChannelHealthSnapshot {
                in_flight: 0,
                consecutive_connection_failures: 0,
                cooling_down: false,
                half_open_probe: false,
            },
            |entry| entry.snapshot(now),
        )
    }

    #[must_use]
    pub fn pressure_snapshot(&self) -> RoutingPressureSnapshot {
        let now = self.inner.clock.now();
        let configured_active_channels = self
            .inner
            .active_channels
            .read()
            .expect("routing active-channel lock poisoned")
            .as_ref()
            .map(HashSet::len);
        let mut tracked_state_channels = 0_usize;
        let mut in_flight_requests = 0_u64;
        let mut cooling_down_channels = 0_u64;
        let mut half_open_channels = 0_u64;
        for shard in &self.inner.channel_states {
            let shard = shard
                .read()
                .expect("routing channel-state shard lock poisoned");
            tracked_state_channels = tracked_state_channels.saturating_add(shard.len());
            for channel in shard.values() {
                let snapshot = channel.snapshot(now);
                in_flight_requests = in_flight_requests.saturating_add(snapshot.in_flight);
                if snapshot.cooling_down {
                    cooling_down_channels = cooling_down_channels.saturating_add(1);
                }
                if snapshot.half_open_probe {
                    half_open_channels = half_open_channels.saturating_add(1);
                }
            }
        }
        let tracked_channels =
            u64::try_from(configured_active_channels.unwrap_or(tracked_state_channels))
                .unwrap_or(u64::MAX);
        let session_affinity_entries = {
            let mut affinity = self
                .inner
                .affinity
                .lock()
                .expect("routing affinity mutex poisoned");
            prune_expired_affinity(&mut affinity, now);
            u64::try_from(affinity.entries.len()).unwrap_or(u64::MAX)
        };
        RoutingPressureSnapshot {
            tracked_channels,
            in_flight_requests,
            cooling_down_channels,
            half_open_channels,
            session_affinity_entries,
        }
    }

    #[must_use]
    pub fn session_affinity_cache_snapshot(&self) -> SessionAffinityCacheSnapshot {
        let now = self.inner.clock.now();
        let mut state = self
            .inner
            .affinity
            .lock()
            .expect("routing affinity mutex poisoned");
        prune_expired_affinity(&mut state, now);
        affinity_cache_snapshot(&state)
    }

    #[must_use]
    pub fn clear_session_affinity_cache(
        &self,
        rule_name: Option<&str>,
    ) -> Option<SessionAffinityCacheClearResult> {
        let now = self.inner.clock.now();
        let mut state = self
            .inner
            .affinity
            .lock()
            .expect("routing affinity mutex poisoned");
        prune_expired_affinity(&mut state, now);

        let before = state.entries.len();
        if let Some(rule_name) = rule_name {
            let fingerprint = state.active_rules.iter().find_map(|(fingerprint, name)| {
                name.as_ref()
                    .eq_ignore_ascii_case(rule_name)
                    .then_some(*fingerprint)
            })?;
            state
                .entries
                .retain(|key, _| key.rule_fingerprint != fingerprint);
        } else {
            state.entries.clear();
        }
        rebuild_affinity_recency(&mut state);
        Some(SessionAffinityCacheClearResult {
            cleared_entries: u64::try_from(before.saturating_sub(state.entries.len()))
                .unwrap_or(u64::MAX),
            cache: affinity_cache_snapshot(&state),
        })
    }

    /// Replaces the process-wide passive-health policy for future connection
    /// failures and half-open probe failures. Existing cooldown deadlines are
    /// intentionally retained; new failure transitions use the new cooldown.
    pub fn update_policy(&self, policy: PassiveHealthPolicy) {
        assert!(
            policy.connection_failure_threshold > 0,
            "connection failure threshold must be positive"
        );
        assert!(
            !policy.cooldown.is_zero(),
            "passive health cooldown must be positive"
        );
        *self
            .inner
            .policy
            .lock()
            .expect("routing policy mutex poisoned") = policy;
    }
    /// Retains runtime health only for channels in the next snapshot, except old
    /// identities which still have an active lease from an earlier snapshot.
    pub fn reconcile(&self, snapshot: &CompiledRuntimeConfig) {
        let active_channels = snapshot
            .channels()
            .map(|channel| ChannelIdentity::from_channel(channel))
            .collect::<HashSet<_>>();
        {
            let mut active = self
                .inner
                .active_channels
                .write()
                .expect("routing active-channel lock poisoned");
            for shard in &self.inner.channel_states {
                shard
                    .write()
                    .expect("routing channel-state shard lock poisoned")
                    .retain(|identity, channel| {
                        let is_active = active_channels.contains(identity);
                        channel.active.store(is_active, Ordering::SeqCst);
                        is_active || channel.in_flight.load(Ordering::SeqCst) > 0
                    });
            }
            for identity in &active_channels {
                self.inner.channel_states[channel_state_shard(identity)]
                    .write()
                    .expect("routing channel-state shard lock poisoned")
                    .entry(identity.clone())
                    .or_insert_with(|| Arc::new(ChannelState::new(true)))
                    .active
                    .store(true, Ordering::SeqCst);
            }
            *active = Some(active_channels);
        }
        // Cursor state is an optimization, not routing health. Clearing it makes
        // successful reload work proportional to active channels and bounds it to
        // selections made in the current generation.
        for shard in &self.inner.round_robin {
            shard
                .lock()
                .expect("routing round-robin mutex poisoned")
                .clear();
        }
        reconcile_affinity(&self.inner, snapshot);
    }
    #[must_use]
    pub fn select_operation_with_affinity(
        &self,
        snapshot: &CompiledRuntimeConfig,
        key: &CompiledApiKey,
        operation: ApiOperation,
        protocol: crate::domain::RequestProtocol,
        model: &str,
        affinity: Option<SessionAffinityMatch>,
    ) -> SelectionResult {
        self.select_operation_with_affinity_excluding(
            snapshot,
            key,
            operation,
            protocol,
            model,
            affinity,
            &[],
        )
    }

    #[must_use]
    #[allow(clippy::too_many_arguments)]
    pub(crate) fn select_preferred_websocket_candidate(
        &self,
        snapshot: &CompiledRuntimeConfig,
        key: &CompiledApiKey,
        model: &str,
        preferred_channel_id: Uuid,
        preferred_upstream_model: &str,
        affinity: Option<SessionAffinityMatch>,
        excluded_candidate_slots: &[usize],
    ) -> Option<SelectedRoute> {
        let rule = snapshot.operation_rule(ApiOperation::ResponsesWebSocket, model)?;
        if !key.permits_route(rule.route_slot()) {
            return None;
        }
        let affinity = prepare_affinity(&self.inner, key, &rule, affinity);
        let now = self.inner.clock.now();
        let eligible = |candidate: &CompiledCandidate| {
            candidate_eligible(
                candidate,
                key,
                excluded_candidate_slots,
                ChannelCapability::ResponsesWebSocket,
                &self.inner,
                now,
            )
        };
        let tier = rule
            .tiers()
            .iter()
            .find(|tier| tier.candidates().iter().any(&eligible))?;
        let candidate = tier.candidates().iter().find(|candidate| {
            candidate.channel().id() == preferred_channel_id
                && candidate.upstream_model().as_ref() == preferred_upstream_model
                && eligible(candidate)
        })?;
        let candidate_slot = candidate.candidate_slot();
        let channel_slot = candidate.channel_slot();
        let channel = Arc::clone(candidate.channel());
        let upstream_model = Arc::clone(candidate.upstream_model());
        let candidate_identity = RouteCandidateIdentity {
            channel_id: channel.id(),
            upstream_model: Arc::clone(&upstream_model),
        };
        let identity = ChannelIdentity::from_channel(&channel);
        let (channel_state, half_open_claim) = try_acquire_channel(&self.inner, &identity, now)?;
        let cache_hit = affinity
            .as_ref()
            .and_then(|affinity| affinity.preferred_candidate.as_ref())
            == Some(&candidate_identity);
        // A continuation on its origin socket must not evict or rebind a different session route.
        let affinity =
            affinity.filter(|affinity| affinity.preferred_candidate.is_none() || cache_hit);
        let affinity_binding = affinity.as_ref().map(|affinity| AffinityBinding {
            key: affinity.key,
            ttl: affinity.ttl,
            candidate: candidate_identity.clone(),
            cache_hit,
        });
        let affinity_selection = affinity.as_ref().map(|affinity| SessionAffinitySelection {
            rule_name: Arc::clone(&affinity.rule_name),
            cache_hit,
        });
        Some(SelectedRoute {
            rule,
            channel,
            candidate_slot,
            channel_slot,
            upstream_model,
            session_affinity: affinity_selection,
            lease: ChannelLease {
                inner: Arc::clone(&self.inner),
                identity,
                state: channel_state,
                half_open_claim,
                affinity: affinity_binding,
                released: false,
            },
        })
    }

    /// Read-only upgrade preflight: do not select a channel, advance weights,
    /// populate affinity, or claim a half-open probe before `response.create`.
    #[must_use]
    pub(crate) fn has_available_websocket_route(
        &self,
        snapshot: &CompiledRuntimeConfig,
        key: &CompiledApiKey,
        connector_available: impl Fn(&CompiledChannel) -> bool,
    ) -> bool {
        let now = self.inner.clock.now();
        snapshot.model_rules().any(|rule| {
            rule.api_operation() == ApiOperation::ResponsesWebSocket
                && key.permits_route(rule.route_slot())
                && rule.tiers().iter().any(|tier| {
                    tier.candidates().iter().any(|candidate| {
                        candidate_eligible(
                            candidate,
                            key,
                            &[],
                            ChannelCapability::ResponsesWebSocket,
                            &self.inner,
                            now,
                        ) && connector_available(candidate.channel())
                    })
                })
        })
    }

    /// Selects a route while excluding channel/model candidates already
    /// attempted by the same client request. Exclusions are applied after
    /// authorization and before priority/weight selection, so another model on
    /// the same physical channel remains eligible.
    #[must_use]
    #[allow(clippy::too_many_arguments)]
    pub fn select_operation_with_affinity_excluding(
        &self,
        snapshot: &CompiledRuntimeConfig,
        key: &CompiledApiKey,
        operation: ApiOperation,
        protocol: crate::domain::RequestProtocol,
        model: &str,
        affinity: Option<SessionAffinityMatch>,
        excluded_candidate_slots: &[usize],
    ) -> SelectionResult {
        let capability = ChannelCapability::for_operation(operation, protocol);
        let Some(rule) = snapshot.operation_rule(operation, model) else {
            return SelectionResult::UnknownOrInaccessibleModel;
        };
        if !key.permits_route(rule.route_slot()) {
            return SelectionResult::UnknownOrInaccessibleModel;
        }
        let affinity = prepare_affinity(&self.inner, key, &rule, affinity);
        let now = self.inner.clock.now();
        let eligible = |candidate: &CompiledCandidate| {
            candidate_eligible(
                candidate,
                key,
                excluded_candidate_slots,
                capability,
                &self.inner,
                now,
            )
        };
        let preserve_inapplicable_affinity = affinity
            .as_ref()
            .and_then(|affinity| affinity.preferred_candidate.as_ref())
            .is_some_and(|preferred| {
                rule.tiers()
                    .iter()
                    .flat_map(|tier| tier.candidates())
                    .any(|candidate| {
                        preferred.matches(candidate)
                            && key.permits_route_candidate(candidate.channel_slot())
                            && !excluded_candidate_slots.contains(&candidate.candidate_slot())
                            && !capability.permits(candidate.channel())
                            && usable(
                                &self.inner,
                                &ChannelIdentity::from_channel(candidate.channel()),
                                now,
                            )
                    })
            });
        for tier in rule.tiers() {
            let mut allow_affinity = true;
            loop {
                let (candidate, cache_hit) = {
                    let affinity_candidate = allow_affinity
                        .then(|| {
                            affinity
                                .as_ref()
                                .and_then(|affinity| affinity.preferred_candidate.as_ref())
                                .and_then(|preferred| {
                                    tier.candidates().iter().find_map(|candidate| {
                                        let channel_slot = candidate.channel_slot();
                                        let channel = candidate.channel();
                                        (preferred.matches(candidate) && eligible(candidate)).then(
                                            || {
                                                (
                                                    candidate.candidate_slot(),
                                                    channel_slot,
                                                    Arc::clone(channel),
                                                    Arc::clone(candidate.upstream_model()),
                                                )
                                            },
                                        )
                                    })
                                })
                        })
                        .flatten();
                    let cache_hit = affinity_candidate.is_some();
                    let candidate = affinity_candidate.or_else(|| match tier.strategy() {
                        SelectionStrategy::WeightedRandom => {
                            weighted_ticket(tier, &*self.inner.entropy, eligible)
                        }
                        SelectionStrategy::WeightedRoundRobin => {
                            let round_robin_key = RoundRobinKey {
                                rule_id: rule.id(),
                                priority: tier.priority(),
                                tier_fingerprint: tier.fingerprint(),
                                routing_scope_fingerprint: key.routing_scope_fingerprint(),
                                capability,
                            };
                            let candidates_are_active = tier
                                .candidates()
                                .iter()
                                .filter(|candidate| {
                                    capability.permits(candidate.channel())
                                        && key.permits_route_candidate(candidate.channel_slot())
                                        && !excluded_candidate_slots
                                            .contains(&candidate.candidate_slot())
                                })
                                .all(|candidate| {
                                    channel_is_active(
                                        &self.inner,
                                        &ChannelIdentity::from_channel(candidate.channel()),
                                    )
                                });
                            if candidates_are_active {
                                let shard = round_robin_shard(&round_robin_key);
                                let mut shard = self.inner.round_robin[shard]
                                    .lock()
                                    .expect("routing round-robin mutex poisoned");
                                smooth_round_robin(
                                    shard.entry(round_robin_key).or_default(),
                                    tier,
                                    eligible,
                                )
                            } else {
                                // A request may still hold an old snapshot after reload.
                                // It can route and hold a lease, but cannot grow state for
                                // a retired connectivity identity.
                                smooth_round_robin(&mut HashMap::new(), tier, eligible)
                            }
                        }
                    });
                    (candidate, cache_hit)
                };
                let Some((candidate_slot, channel_slot, channel, upstream_model)) = candidate
                else {
                    break;
                };
                let candidate_identity = RouteCandidateIdentity {
                    channel_id: channel.id(),
                    upstream_model: Arc::clone(&upstream_model),
                };
                let identity = ChannelIdentity::from_channel(&channel);
                let Some((channel_state, half_open_claim)) =
                    try_acquire_channel(&self.inner, &identity, now)
                else {
                    // Another request won the half-open probe between candidate
                    // inspection and lease acquisition. Re-evaluate this tier.
                    allow_affinity = false;
                    continue;
                };
                let affinity_binding = affinity
                    .as_ref()
                    .filter(|_| !preserve_inapplicable_affinity)
                    .map(|affinity| AffinityBinding {
                        key: affinity.key,
                        ttl: affinity.ttl,
                        candidate: candidate_identity.clone(),
                        cache_hit,
                    });
                let affinity_selection =
                    affinity.as_ref().map(|affinity| SessionAffinitySelection {
                        rule_name: Arc::clone(&affinity.rule_name),
                        cache_hit,
                    });
                let stale_affinity = affinity
                    .as_ref()
                    .and_then(|affinity| affinity.preferred_candidate.as_ref())
                    .filter(|_| !cache_hit && !preserve_inapplicable_affinity);
                let selected = SelectedRoute {
                    rule,
                    channel,
                    candidate_slot,
                    channel_slot,
                    upstream_model,
                    session_affinity: affinity_selection,
                    lease: ChannelLease {
                        inner: Arc::clone(&self.inner),
                        identity,
                        state: channel_state,
                        half_open_claim,
                        affinity: affinity_binding,
                        released: false,
                    },
                };
                if let (Some(affinity), Some(candidate)) = (&affinity, stale_affinity) {
                    affinity_remove_if_candidate(&self.inner, affinity.key, candidate);
                }
                return SelectionResult::Selected(selected);
            }
        }
        // A different transport must not erase or rebind a healthy session.
        if !preserve_inapplicable_affinity
            && let Some(affinity) = &affinity
            && let Some(candidate) = affinity.preferred_candidate.as_ref()
        {
            affinity_remove_if_candidate(&self.inner, affinity.key, candidate);
        }
        SelectionResult::NoHealthyChannel { rule }
    }
}

pub(super) fn prepare_affinity(
    inner: &RuntimeInner,
    key: &CompiledApiKey,
    rule: &CompiledModelRule,
    affinity: Option<SessionAffinityMatch>,
) -> Option<PreparedAffinity> {
    affinity.map(|affinity| {
        let cache_key = AffinityCacheKey {
            rule_fingerprint: affinity.rule_fingerprint,
            api_key_id: key.id(),
            model_rule_id: rule.id(),
            session_hash: affinity.session_hash,
        };
        PreparedAffinity {
            preferred_candidate: affinity_lookup(inner, cache_key),
            key: cache_key,
            rule_name: affinity.rule_name,
            ttl: affinity.ttl,
        }
    })
}

pub(super) fn reconcile_affinity(inner: &RuntimeInner, snapshot: &CompiledRuntimeConfig) {
    let settings = snapshot.system_settings().session_affinity();
    let active_rules = settings
        .rules()
        .iter()
        .map(|rule| (rule.fingerprint(), Arc::from(rule.name())))
        .collect::<HashMap<_, _>>();
    let now = inner.clock.now();
    let mut state = inner
        .affinity
        .lock()
        .expect("session affinity mutex poisoned");
    state.enabled = settings.enabled();
    state.max_entries = settings.max_entries();
    if !state.enabled {
        state.active_rules = active_rules;
        state.entries.clear();
        state.recency.clear();
        return;
    }
    if state.active_rules != active_rules {
        state.active_rules = active_rules;
        let active_rules = state.active_rules.clone();
        state.entries.retain(|key, entry| {
            active_rules.contains_key(&key.rule_fingerprint) && entry.expires_at > now
        });
        rebuild_affinity_recency(&mut state);
    }
    trim_affinity_state(&mut state);
}

pub(super) fn affinity_lookup(
    inner: &RuntimeInner,
    key: AffinityCacheKey,
) -> Option<RouteCandidateIdentity> {
    let now = inner.clock.now();
    let mut state = inner
        .affinity
        .lock()
        .expect("session affinity mutex poisoned");
    if !state.enabled || !state.active_rules.contains_key(&key.rule_fingerprint) {
        return None;
    }
    let entry = state.entries.get(&key).cloned()?;
    if entry.expires_at <= now {
        state.entries.remove(&key);
        return None;
    }
    Some(entry.candidate)
}

pub(super) fn affinity_store(inner: &RuntimeInner, binding: &AffinityBinding) {
    let now = inner.clock.now();
    let mut state = inner
        .affinity
        .lock()
        .expect("session affinity mutex poisoned");
    if !state.enabled
        || state.max_entries == 0
        || !state
            .active_rules
            .contains_key(&binding.key.rule_fingerprint)
    {
        return;
    }
    state.next_generation = state.next_generation.wrapping_add(1).max(1);
    let generation = state.next_generation;
    state.entries.insert(
        binding.key,
        AffinityEntry {
            candidate: binding.candidate.clone(),
            expires_at: now + binding.ttl,
            generation,
        },
    );
    state.recency.push_back((binding.key, generation));
    trim_affinity_state(&mut state);
    compact_affinity_recency(&mut state);
}

pub(super) fn affinity_remove_if_candidate(
    inner: &RuntimeInner,
    key: AffinityCacheKey,
    expected_candidate: &RouteCandidateIdentity,
) {
    let mut state = inner
        .affinity
        .lock()
        .expect("session affinity mutex poisoned");
    if state
        .entries
        .get(&key)
        .is_some_and(|entry| entry.candidate == *expected_candidate)
    {
        state.entries.remove(&key);
    }
}

pub(super) fn trim_affinity_state(state: &mut AffinityState) {
    while state.entries.len() > state.max_entries {
        let Some((key, generation)) = state.recency.pop_front() else {
            if let Some(key) = state.entries.keys().next().copied() {
                state.entries.remove(&key);
                continue;
            }
            break;
        };
        if state
            .entries
            .get(&key)
            .is_some_and(|entry| entry.generation == generation)
        {
            state.entries.remove(&key);
        }
    }
}

pub(super) fn prune_expired_affinity(state: &mut AffinityState, now: Duration) {
    let before = state.entries.len();
    state.entries.retain(|key, entry| {
        state.active_rules.contains_key(&key.rule_fingerprint) && entry.expires_at > now
    });
    if state.entries.len() != before {
        rebuild_affinity_recency(state);
    }
}

pub(super) fn affinity_cache_snapshot(state: &AffinityState) -> SessionAffinityCacheSnapshot {
    let mut counts = HashMap::<[u8; 32], u64>::new();
    for key in state.entries.keys() {
        let count = counts.entry(key.rule_fingerprint).or_default();
        *count = count.saturating_add(1);
    }
    let mut rules = state
        .active_rules
        .iter()
        .map(|(fingerprint, name)| SessionAffinityRuleCacheSnapshot {
            name: name.to_string(),
            entries: counts.get(fingerprint).copied().unwrap_or_default(),
        })
        .collect::<Vec<_>>();
    rules.sort_unstable_by(|left, right| left.name.cmp(&right.name));
    SessionAffinityCacheSnapshot {
        enabled: state.enabled,
        max_entries: u64::try_from(state.max_entries).unwrap_or(u64::MAX),
        total_entries: u64::try_from(state.entries.len()).unwrap_or(u64::MAX),
        rules,
    }
}

pub(super) fn compact_affinity_recency(state: &mut AffinityState) {
    let threshold = state.entries.len().saturating_mul(4).saturating_add(1_024);
    if state.recency.len() <= threshold {
        return;
    }
    rebuild_affinity_recency(state);
}

pub(super) fn rebuild_affinity_recency(state: &mut AffinityState) {
    let mut entries = state
        .entries
        .iter()
        .map(|(key, entry)| (*key, entry.generation))
        .collect::<Vec<_>>();
    entries.sort_unstable_by_key(|(_, generation)| *generation);
    state.recency = entries.into();
}

pub(super) fn try_acquire_channel(
    inner: &RuntimeInner,
    identity: &ChannelIdentity,
    now: Duration,
) -> Option<(Arc<ChannelState>, u64)> {
    let channel =
        channel_state(inner, identity).unwrap_or_else(|| channel_state_or_insert(inner, identity));
    let half_open_claim = channel.try_acquire(now)?;
    Some((channel, half_open_claim))
}

pub(super) fn channel_state(
    inner: &RuntimeInner,
    identity: &ChannelIdentity,
) -> Option<Arc<ChannelState>> {
    inner.channel_states[channel_state_shard(identity)]
        .read()
        .expect("routing channel-state shard lock poisoned")
        .get(identity)
        .cloned()
}

pub(super) fn channel_state_or_insert(
    inner: &RuntimeInner,
    identity: &ChannelIdentity,
) -> Arc<ChannelState> {
    if let Some(channel) = channel_state(inner, identity) {
        return channel;
    }
    let active_channels = inner
        .active_channels
        .read()
        .expect("routing active-channel lock poisoned");
    let active = active_channels
        .as_ref()
        .is_none_or(|channels| channels.contains(identity));
    Arc::clone(
        inner.channel_states[channel_state_shard(identity)]
            .write()
            .expect("routing channel-state shard lock poisoned")
            .entry(identity.clone())
            .or_insert_with(|| Arc::new(ChannelState::new(active))),
    )
}

pub(super) fn channel_state_shard(identity: &ChannelIdentity) -> usize {
    let mut hasher = std::collections::hash_map::DefaultHasher::new();
    identity.hash(&mut hasher);
    (hasher.finish() % CHANNEL_STATE_SHARDS as u64) as usize
}

pub(super) fn round_robin_shard(key: &RoundRobinKey) -> usize {
    let mut hasher = std::collections::hash_map::DefaultHasher::new();
    key.hash(&mut hasher);
    (hasher.finish() % ROUND_ROBIN_SHARDS as u64) as usize
}

pub(super) fn channel_is_active(inner: &RuntimeInner, identity: &ChannelIdentity) -> bool {
    let shard = inner.channel_states[channel_state_shard(identity)]
        .read()
        .expect("routing channel-state shard lock poisoned");
    if let Some(channel) = shard.get(identity) {
        return channel.active.load(Ordering::SeqCst);
    }
    drop(shard);
    inner
        .active_channels
        .read()
        .expect("routing active-channel lock poisoned")
        .as_ref()
        .is_none_or(|channels| channels.contains(identity))
}

pub(super) fn usable(inner: &RuntimeInner, identity: &ChannelIdentity, now: Duration) -> bool {
    inner.channel_states[channel_state_shard(identity)]
        .read()
        .expect("routing channel-state shard lock poisoned")
        .get(identity)
        .is_none_or(|channel| channel.is_usable(now))
}

pub(super) fn candidate_eligible(
    candidate: &CompiledCandidate,
    key: &CompiledApiKey,
    excluded_candidate_slots: &[usize],
    capability: ChannelCapability,
    inner: &RuntimeInner,
    now: Duration,
) -> bool {
    capability.permits(candidate.channel())
        && key.permits_route_candidate(candidate.channel_slot())
        && !excluded_candidate_slots.contains(&candidate.candidate_slot())
        && usable(
            inner,
            &ChannelIdentity::from_channel(candidate.channel()),
            now,
        )
}

pub(super) fn weighted_ticket(
    tier: &CompiledRouteTier,
    entropy: &dyn Entropy,
    eligible: impl Fn(&CompiledCandidate) -> bool,
) -> Option<(usize, usize, Arc<CompiledChannel>, Arc<str>)> {
    loop {
        let total = tier
            .candidates()
            .iter()
            .filter(|candidate| eligible(candidate))
            .map(|candidate| u64::from(candidate.weight()))
            .sum::<u64>();
        if total == 0 {
            return None;
        }
        let zone = u64::MAX - (u64::MAX % total);
        let ticket = loop {
            let value = entropy.next_u64();
            if value < zone {
                break value % total;
            }
        };
        let mut remaining = ticket;
        let mut observed_total = 0_u64;
        let mut selected = None;
        for candidate in tier.candidates() {
            let slot = candidate.channel_slot();
            let channel = candidate.channel();
            if !eligible(candidate) {
                continue;
            }
            let weight = u64::from(candidate.weight());
            observed_total += weight;
            if selected.is_none() && remaining < weight {
                selected = Some((
                    candidate.candidate_slot(),
                    slot,
                    Arc::clone(channel),
                    Arc::clone(candidate.upstream_model()),
                ));
            } else if selected.is_none() {
                remaining -= weight;
            }
        }
        if observed_total == total {
            return selected;
        }
        // Channel health may change between the two allocation-free scans.
        // Retry with a fresh total so the ticket always corresponds to the
        // exact candidate set observed by the selection pass.
    }
}

pub(super) fn smooth_round_robin(
    current: &mut HashMap<RouteCandidateIdentity, i64>,
    tier: &CompiledRouteTier,
    eligible: impl Fn(&CompiledCandidate) -> bool,
) -> Option<(usize, usize, Arc<CompiledChannel>, Arc<str>)> {
    let mut total = 0_i64;
    let mut winner = None::<(usize, usize, Arc<CompiledChannel>, Arc<str>, i64)>;
    for candidate in tier.candidates() {
        let channel_slot = candidate.channel_slot();
        let candidate_slot = candidate.candidate_slot();
        let channel = candidate.channel();
        if !eligible(candidate) {
            continue;
        }
        total += i64::from(candidate.weight());
        let candidate_identity = RouteCandidateIdentity::from_candidate(candidate);
        let value = current.entry(candidate_identity).or_insert(0);
        *value += i64::from(candidate.weight());
        if winner
            .as_ref()
            .is_none_or(|(_, _, _, _, winner_value)| *value > *winner_value)
        {
            winner = Some((
                candidate_slot,
                channel_slot,
                Arc::clone(channel),
                Arc::clone(candidate.upstream_model()),
                *value,
            ));
        }
    }
    let (candidate_slot, channel_slot, winner, upstream_model, _) = winner?;
    let winner_identity = RouteCandidateIdentity {
        channel_id: winner.id(),
        upstream_model: Arc::clone(&upstream_model),
    };
    *current
        .get_mut(&winner_identity)
        .expect("winner candidate exists") -= total;
    Some((candidate_slot, channel_slot, winner, upstream_model))
}

#[allow(clippy::large_enum_variant)] // keep successful selection free of request-level boxing
pub enum SelectionResult {
    UnknownOrInaccessibleModel,
    NoHealthyChannel { rule: Arc<CompiledModelRule> },
    Selected(SelectedRoute),
}
impl SelectionResult {
    #[must_use]
    pub fn is_none(&self) -> bool {
        matches!(
            self,
            Self::UnknownOrInaccessibleModel | Self::NoHealthyChannel { .. }
        )
    }
}

pub struct SelectedRoute {
    pub rule: Arc<CompiledModelRule>,
    pub channel: Arc<CompiledChannel>,
    pub candidate_slot: usize,
    pub channel_slot: usize,
    pub upstream_model: Arc<str>,
    pub session_affinity: Option<SessionAffinitySelection>,
    pub lease: ChannelLease,
}

/// Releases in-flight accounting when the selected response completes or is cancelled.
/// It is deliberately non-cloneable so every selection has exactly one lease owner.
pub struct ChannelLease {
    pub(super) inner: Arc<RuntimeInner>,
    pub(super) identity: ChannelIdentity,
    pub(super) state: Arc<ChannelState>,
    pub(super) half_open_claim: u64,
    pub(super) affinity: Option<AffinityBinding>,
    pub(super) released: bool,
}
impl ChannelLease {
    pub fn request_succeeded(&mut self) {
        if let Some(affinity) = self.affinity.as_ref() {
            affinity_store(&self.inner, affinity);
        }
    }

    pub fn request_failed(&mut self) {
        if let Some(affinity) = self.affinity.as_ref()
            && affinity.cache_hit
        {
            affinity_remove_if_candidate(&self.inner, affinity.key, &affinity.candidate);
        }
    }

    pub fn response_headers_received(&mut self) {
        self.state.response_headers_received();
    }
    pub fn connection_failed(&mut self) {
        let now = self.inner.clock.now();
        let policy = *self
            .inner
            .policy
            .lock()
            .expect("routing policy mutex poisoned");
        self.state
            .connection_failed(policy.connection_failure_threshold, now + policy.cooldown);
    }
    /// A half-open request reached neither response headers nor a known-success
    /// state. Reopen the cooldown without treating ordinary header timeouts as
    /// connection failures.
    pub fn probe_failed(&mut self) {
        if self.half_open_claim == 0 {
            return;
        }
        let now = self.inner.clock.now();
        let policy = *self
            .inner
            .policy
            .lock()
            .expect("routing policy mutex poisoned");
        self.state
            .probe_failed(self.half_open_claim, now + policy.cooldown);
    }
}
impl Drop for ChannelLease {
    fn drop(&mut self) {
        if self.released {
            return;
        }
        let remaining = self.state.release();
        // Cancellation is neutral. Explicit failed-probe transitions reopen cooldown.
        if self.half_open_claim != 0 {
            let _ = self.state.cooldown_state.compare_exchange(
                self.half_open_claim,
                self.half_open_claim & COOLDOWN_MILLIS_MASK,
                Ordering::SeqCst,
                Ordering::SeqCst,
            );
        }
        if remaining == 0 && !self.state.active.load(Ordering::SeqCst) {
            let mut shard = self.inner.channel_states[channel_state_shard(&self.identity)]
                .write()
                .expect("routing channel-state shard lock poisoned");
            let remove = shard.get(&self.identity).is_some_and(|current| {
                Arc::ptr_eq(current, &self.state)
                    && current.in_flight.load(Ordering::SeqCst) == 0
                    && !current.active.load(Ordering::SeqCst)
            });
            if remove {
                shard.remove(&self.identity);
            }
        }
        self.released = true;
    }
}
