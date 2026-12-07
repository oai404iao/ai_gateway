use serde_json::json;

use super::*;

const CHAT: ApiFormat = ApiFormat::OpenAiChatCompletions;
const RESPONSES: ApiFormat = ApiFormat::OpenAiResponses;
const IMAGES: ApiFormat = ApiFormat::OpenAiImages;

fn document(format: &str) -> Value {
    json!({"version": 1, "api_format": format})
}

#[test]
fn compiler_rejects_unknown_protected_conflicting_and_cross_format_documents() {
    let cases = [
        json!({"version": 1, "api_format": "open_ai_chat_completions", "script": "secret-document-value"}),
        json!({"version": 1, "api_format": "open_ai_chat_completions", "request_headers": {"set": {"authorization": "secret-document-value"}}}),
        json!({"version": 1, "api_format": "open_ai_chat_completions", "request_headers": {"set": {"x-trace": "first"}, "remove": ["x-trace"]}}),
        document("open_ai_responses"),
    ];

    for document in cases {
        let error = compile_document(&document, CHAT).unwrap_err();
        let rendered = format!("{error:?} {error}");
        assert!(!rendered.contains("secret-document-value"));
        assert!(!rendered.contains("authorization"));
    }
}

#[test]
fn compiler_limits_sse_selectors_and_protects_immutable_envelope_fields() {
    let selector = json!({
        "version": 1,
        "api_format": "open_ai_chat_completions",
        "sse": [{"event": "response.completed", "json": []}]
    });
    assert!(matches!(
        compile_document(&selector, CHAT),
        Err(TransformCompileError::UnsupportedSseEvent)
    ));

    let images_selector = json!({
        "version": 1,
        "api_format": "open_ai_images",
        "sse": [{"event": "image_generation.partial_image", "json": []}]
    });
    assert!(matches!(
        compile_document(&images_selector, IMAGES),
        Err(TransformCompileError::UnsupportedSseEvent)
    ));

    let immutable = json!({
        "version": 1,
        "api_format": "open_ai_responses",
        "sse": [{
            "event": "response.completed",
            "json": [{"op": "replace", "path": "/response/id", "value": "secret-document-value"}]
        }]
    });
    let error = compile_document(&immutable, RESPONSES).unwrap_err();
    assert!(matches!(error, TransformCompileError::ProtectedSseJsonPath));
    assert!(!error.to_string().contains("secret-document-value"));
}

#[test]
fn compiler_rejects_sse_patches_mutating_service_tier_or_usage() {
    for path in ["/service_tier", "/usage", "/usage/prompt_tokens"] {
        let document = json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "sse": [{
                "event": "chat.completion.chunk",
                "json": [{"op": "replace", "path": path, "value": "tampered"}]
            }]
        });
        assert!(
            matches!(
                compile_document(&document, CHAT),
                Err(TransformCompileError::ProtectedSseJsonPath)
            ),
            "chat SSE path {path} must be protected"
        );
    }

    for path in [
        "/service_tier",
        "/usage",
        "/usage/input_tokens",
        "/response/service_tier",
        "/response/usage",
        "/response/usage/input_tokens",
    ] {
        let document = json!({
            "version": 1,
            "api_format": "open_ai_responses",
            "sse": [{
                "event": "response.completed",
                "json": [{"op": "replace", "path": path, "value": "tampered"}]
            }]
        });
        assert!(
            matches!(
                compile_document(&document, RESPONSES),
                Err(TransformCompileError::ProtectedSseJsonPath)
            ),
            "responses SSE path {path} must be protected"
        );
    }
}

#[test]
fn image_noop_transform_layers_compose_without_sse_state() {
    let plan = compile_document(
        &json!({"version": 1, "api_format": "open_ai_images"}),
        IMAGES,
    )
    .unwrap();

    let composed = TransformPlan::compose(&plan, &plan).unwrap();

    assert!(composed.sse_event_patches().is_empty());
}

#[test]
fn compose_keeps_template_defaults_before_channel_overrides() {
    let defaults = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_headers": {"set": {"x-layer": "template"}},
            "request_json": [{"op": "add", "path": "/metadata/template", "value": true}]
        }),
        CHAT,
    )
    .unwrap();
    let override_plan = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_headers": {"set": {"x-layer": "channel"}},
            "request_json": [{"op": "add", "path": "/metadata/channel", "value": true}]
        }),
        CHAT,
    )
    .unwrap();

    let plan = TransformPlan::compose(&defaults, &override_plan).unwrap();
    let headers = plan.request_headers().operations();
    assert_eq!(headers.len(), 2);
    assert!(matches!(
        &headers[0],
        HeaderOperation::Set { name, value }
            if name == "x-layer" && value == "template"
    ));
    assert!(matches!(
        &headers[1],
        HeaderOperation::Set { name, value }
            if name == "x-layer" && value == "channel"
    ));
    let paths = plan
        .request_json()
        .operations()
        .iter()
        .map(|operation| operation_path(operation).as_str())
        .collect::<Vec<_>>();
    assert_eq!(paths, ["/metadata/template", "/metadata/channel"]);
}

#[test]
fn debug_redacts_transform_operations_values_and_pointers() {
    let header_name = "x-sentinel-header-name";
    let header_value = "sentinel-header-value";
    let pointer = "/sentinel-json-pointer";
    let json_value = "sentinel-json-value";
    let sse_pointer = "/sentinel-sse-pointer";
    let sse_value = "sentinel-sse-value";
    let plan = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_responses",
            "request_headers": {"set": {header_name: header_value}},
            "request_json": [{"op": "add", "path": pointer, "value": json_value}],
            "sse": [{
                "event": "response.output_text.delta",
                "json": [{"op": "add", "path": sse_pointer, "value": sse_value}]
            }]
        }),
        RESPONSES,
    )
    .unwrap();

    let mut rendered = format!("{plan:?}");
    rendered.push_str(&format!("{:?}", plan.request_headers().operations()));
    rendered.push_str(&format!("{:?}", plan.request_json().operations()));
    rendered.push_str(&format!("{:?}", plan.sse_event_patches()));
    for operation in plan.request_json().operations() {
        rendered.push_str(&format!("{:?}", operation_path(operation)));
    }
    for entry in plan.sse_event_patches().responses_entries().unwrap() {
        rendered.push_str(&format!("{entry:?} {:?}", entry.json().operations()));
        for operation in entry.json().operations() {
            rendered.push_str(&format!("{:?}", operation_path(operation)));
        }
    }

    for sentinel in [
        header_name,
        header_value,
        pointer,
        json_value,
        sse_pointer,
        sse_value,
    ] {
        assert!(!rendered.contains(sentinel), "debug leaked {sentinel}");
    }
}

#[test]
fn compiler_rejects_root_request_and_sse_patches() {
    let request_root = json!({
        "version": 1,
        "api_format": "open_ai_chat_completions",
        "request_json": [{"op": "replace", "path": "", "value": "sentinel-root-value"}]
    });
    assert!(matches!(
        compile_document(&request_root, CHAT),
        Err(TransformCompileError::RootJsonPointer)
    ));

    let sse_root = json!({
        "version": 1,
        "api_format": "open_ai_responses",
        "sse": [{
            "event": "response.output_text.delta",
            "json": [{"op": "replace", "path": "", "value": "sentinel-sse-root-value"}]
        }]
    });
    assert!(matches!(
        compile_document(&sse_root, RESPONSES),
        Err(TransformCompileError::RootJsonPointer)
    ));
}

#[test]
fn composition_rejects_removed_ancestors_but_allows_overrides_and_recovery() {
    let removed_ancestor = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_json": [{"op": "remove", "path": "/metadata"}]
        }),
        CHAT,
    )
    .unwrap();
    let descendant_patch = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_json": [{"op": "add", "path": "/metadata/channel", "value": true}]
        }),
        CHAT,
    )
    .unwrap();
    assert!(matches!(
        TransformPlan::compose(&removed_ancestor, &descendant_patch),
        Err(TransformCompileError::IncompatibleJsonPatchLayers)
    ));

    let same_target_default = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_json": [{"op": "add", "path": "/metadata/flag", "value": "template"}]
        }),
        CHAT,
    )
    .unwrap();
    let same_target_override = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_json": [{"op": "add", "path": "/metadata/flag", "value": "channel"}]
        }),
        CHAT,
    )
    .unwrap();
    assert!(TransformPlan::compose(&same_target_default, &same_target_override).is_ok());

    let recovery = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_json": [{"op": "add", "path": "/metadata", "value": {}}]
        }),
        CHAT,
    )
    .unwrap();
    assert!(TransformPlan::compose(&removed_ancestor, &recovery).is_ok());
}

#[test]
fn executor_applies_header_set_remove_and_rename_in_declared_plan_order() {
    let plan = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_headers": {
                "set": {"x-set": "new"},
                "remove": ["x-remove"],
                "rename": {"x-rename": "x-renamed"}
            }
        }),
        CHAT,
    )
    .unwrap();
    let mut headers = HeaderMap::new();
    headers.insert("x-set", HeaderValue::from_static("old"));
    headers.insert("x-remove", HeaderValue::from_static("discard"));
    headers.append("x-rename", HeaderValue::from_static("first"));
    headers.append("x-rename", HeaderValue::from_static("second"));

    apply_header_plan(&mut headers, plan.request_headers()).unwrap();

    assert_eq!(headers.get("x-set").unwrap(), "new");
    assert!(headers.get("x-remove").is_none());
    assert!(headers.get("x-rename").is_none());
    assert_eq!(headers.get_all("x-renamed").iter().count(), 2);
}

#[test]
fn executor_rejects_headers_declared_hop_by_hop_by_the_client_connection_header() {
    let plan = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_headers": {"set": {"x-client-hop": "changed"}}
        }),
        CHAT,
    )
    .unwrap();
    let mut headers = HeaderMap::new();
    headers.insert("connection", HeaderValue::from_static("x-client-hop"));
    headers.insert("x-client-hop", HeaderValue::from_static("original"));

    assert!(matches!(
        apply_header_plan(&mut headers, plan.request_headers()),
        Err(TransformApplyError::ProtectedHeader)
    ));
    assert_eq!(headers.get("x-client-hop").unwrap(), "original");
}

#[test]
fn connection_parser_keeps_valid_tokens_beside_opaque_bytes() {
    let value = HeaderValue::from_bytes(b" \tx-before\t,\xff, x-after \t").unwrap();

    let names = parse_connection_header_names(&value).collect::<Vec<_>>();

    assert_eq!(
        names,
        [
            HeaderName::from_static("x-before"),
            HeaderName::from_static("x-after"),
        ]
    );
}

#[test]
fn executor_applies_rfc_json_patch_add_replace_and_remove() {
    let plan = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_json": [
                {"op": "add", "path": "/payload/added", "value": true},
                {"op": "add", "path": "/payload/items/-", "value": "tail"},
                {"op": "replace", "path": "/payload/replace", "value": "after"},
                {"op": "remove", "path": "/payload/remove"}
            ]
        }),
        CHAT,
    )
    .unwrap();

    let body = apply_json_patch_plan(
        Bytes::from_static(br#"{"payload":{"items":["head"],"replace":"before","remove":"gone"}}"#),
        plan.request_json(),
    )
    .unwrap();
    let value: Value = serde_json::from_slice(&body).unwrap();

    assert_eq!(value["payload"]["added"], true);
    assert_eq!(value["payload"]["items"], json!(["head", "tail"]));
    assert_eq!(value["payload"]["replace"], "after");
    assert!(value["payload"].get("remove").is_none());
}

#[test]
fn executor_applies_v2_array_merge_conditions_and_current_value_expressions() {
    let plan = compile_document(
        &json!({
            "version": 2,
            "api_format": "open_ai_chat_completions",
            "request_json": [
                {
                    "op": "array_prepend",
                    "path": "/items",
                    "value": "first",
                    "when": {"type": "array"}
                },
                {
                    "op": "array_append",
                    "path": "/items",
                    "value": "last",
                    "when": {"exists": true}
                },
                {
                    "op": "array_insert",
                    "path": "/items",
                    "index": 1,
                    "value": "inserted"
                },
                {
                    "op": "array_remove",
                    "path": "/items",
                    "index": 3
                },
                {
                    "op": "merge",
                    "path": "/metadata",
                    "value": {
                        "original": {"$ref": "current"},
                        "gateway": "console"
                    },
                    "when": {"type": "object"}
                },
                {
                    "op": "replace",
                    "path": "/label",
                    "value": {"$template": "gateway-{{value}}"},
                    "when": {"type": "string"}
                },
                {
                    "op": "add",
                    "path": "/optional",
                    "value": true,
                    "when": {"exists": false}
                }
            ]
        }),
        CHAT,
    )
    .unwrap();

    let body = apply_json_patch_plan(
        Bytes::from_static(
            br#"{"items":["middle","removed"],"metadata":{"source":"client"},"label":"tag"}"#,
        ),
        plan.request_json(),
    )
    .unwrap();
    let value: Value = serde_json::from_slice(&body).unwrap();

    assert_eq!(
        value["items"],
        json!(["first", "inserted", "middle", "last"])
    );
    assert_eq!(
        value["metadata"],
        json!({
            "source": "client",
            "original": {"source": "client"},
            "gateway": "console"
        })
    );
    assert_eq!(value["label"], "gateway-tag");
    assert_eq!(value["optional"], true);
}

#[test]
fn v2_conditions_skip_operations_and_failures_are_atomic() {
    let skip = compile_document(
        &json!({
            "version": 2,
            "api_format": "open_ai_chat_completions",
            "request_json": [{
                "op": "replace",
                "path": "/label",
                "value": "changed",
                "when": {"equals": "different"}
            }]
        }),
        CHAT,
    )
    .unwrap();
    let mut value = json!({"label": "original"});
    apply_json_patch_value(&mut value, skip.request_json()).unwrap();
    assert_eq!(value, json!({"label": "original"}));

    let failing = compile_document(
        &json!({
            "version": 2,
            "api_format": "open_ai_chat_completions",
            "request_json": [
                {"op": "array_append", "path": "/items", "value": "changed"},
                {"op": "array_remove", "path": "/items", "index": 5}
            ]
        }),
        CHAT,
    )
    .unwrap();
    let mut value = json!({"items": ["original"]});
    assert!(matches!(
        apply_json_patch_value(&mut value, failing.request_json()),
        Err(TransformApplyError::PatchFailed)
    ));
    assert_eq!(value, json!({"items": ["original"]}));
}

#[test]
fn compiler_keeps_v1_strict_and_validates_v2_operation_shape_without_leaking_values() {
    let cases = [
        json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_json": [{"op": "array_append", "path": "/items", "value": "secret"}]
        }),
        json!({
            "version": 2,
            "api_format": "open_ai_chat_completions",
            "request_json": [{"op": "array_insert", "path": "/items", "value": "secret"}]
        }),
        json!({
            "version": 2,
            "api_format": "open_ai_chat_completions",
            "request_json": [{
                "op": "replace",
                "path": "/label",
                "value": {"$ref": "other-secret"},
                "when": {"exists": true, "type": "string"}
            }]
        }),
        json!({
            "version": 2,
            "api_format": "open_ai_chat_completions",
            "request_json": [{
                "op": "array_append",
                "path": "/items",
                "value": "secret",
                "when": {"exists": false}
            }]
        }),
    ];

    for document in cases {
        let error = compile_document(&document, CHAT).unwrap_err();
        let rendered = format!("{error:?} {error}");
        assert!(!rendered.contains("secret"));
    }
}

#[test]
fn executor_reports_patch_failure_without_mutating_the_original_body_bytes() {
    let plan = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_json": [
                {"op": "replace", "path": "/payload/value", "value": "changed"},
                {"op": "remove", "path": "/payload/missing"}
            ]
        }),
        CHAT,
    )
    .unwrap();
    let original = Bytes::from_static(br#"{"payload":{"value":"original"}}"#);

    assert!(matches!(
        apply_json_patch_plan(original.clone(), plan.request_json()),
        Err(TransformApplyError::PatchFailed)
    ));
    assert_eq!(original, br#"{"payload":{"value":"original"}}"#.as_slice());
}

#[test]
fn executor_rejects_invalid_json_only_when_a_patch_is_enabled() {
    let patched = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_json": [{"op": "add", "path": "/added", "value": true}]
        }),
        CHAT,
    )
    .unwrap();

    assert!(matches!(
        apply_json_patch_plan(Bytes::from_static(b"not-json"), patched.request_json()),
        Err(TransformApplyError::InvalidJsonBody)
    ));
}

#[test]
fn executor_returns_empty_body_plans_byte_for_byte_without_parsing() {
    let plan = TransformPlan::noop(CHAT);
    let original = Bytes::from_static(b"not-json \xff with unusual whitespace\n");

    let forwarded = apply_json_patch_plan(original.clone(), plan.request_json()).unwrap();

    assert_eq!(forwarded, original);
}

fn sse_plan(document: Value, api_format: ApiFormat) -> SseEventPatchPlan {
    compile_document(&document, api_format)
        .unwrap()
        .sse_event_patches()
        .clone()
}

fn transform_chunks(plan: SseEventPatchPlan, chunks: &[&[u8]]) -> Vec<u8> {
    let mut transformer = SseTransformer::new(plan);
    let mut output = Vec::new();
    for chunk in chunks {
        transformer.push(Bytes::copy_from_slice(chunk));
        while let Some(frame) = transformer.next_frame().unwrap() {
            output.extend_from_slice(&frame);
        }
    }
    if let Some(residual) = transformer.finish() {
        output.extend_from_slice(&residual);
    }
    output
}

#[test]
fn sse_transformer_handles_lf_crlf_and_a_split_crlf_delimiter() {
    let plan = sse_plan(
        json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "sse": [{
                "event": "chat.completion.chunk",
                "json": [{"op": "add", "path": "/patched", "value": true}]
            }]
        }),
        CHAT,
    );
    let output = transform_chunks(
        plan,
        &[
            b"data: {\"object\":\"chat.completion.chunk\"}\r",
            b"\n\r",
            b"\ndata: {\"object\":\"chat.completion.chunk\"}\n",
            b"\n",
        ],
    );

    assert_eq!(
        output,
        b"data: {\"object\":\"chat.completion.chunk\",\"patched\":true}\r\n\r\ndata: {\"object\":\"chat.completion.chunk\",\"patched\":true}\n\n"
    );
}

#[test]
fn sse_transformer_matches_only_format_specific_events_and_event_names() {
    let chat = sse_plan(
        json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "sse": [{"event": "chat.completion.chunk", "json": [{"op": "add", "path": "/patched", "value": "chat"}]}]
        }),
        CHAT,
    );
    assert_eq!(
        transform_chunks(
            chat,
            &[
                b"event: other\ndata: {\"object\":\"chat.completion.chunk\"}\n\n",
                b"data: {\"type\":\"response.output_text.delta\"}\n\n",
            ],
        ),
        b"event: other\ndata: {\"object\":\"chat.completion.chunk\"}\n\ndata: {\"type\":\"response.output_text.delta\"}\n\n"
    );

    let responses = sse_plan(
        json!({
            "version": 1,
            "api_format": "open_ai_responses",
            "sse": [{"event": "response.output_text.delta", "json": [{"op": "add", "path": "/patched", "value": "responses"}]}]
        }),
        RESPONSES,
    );
    assert_eq!(
        transform_chunks(
            responses,
            &[
                b"event: response.completed\ndata: {\"type\":\"response.output_text.delta\"}\n\n",
                b"event: response.output_text.delta\ndata: {\"type\":\"response.completed\"}\n\n",
                b"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\"}\n\n",
            ],
        ),
        b"event: response.completed\ndata: {\"type\":\"response.output_text.delta\"}\n\nevent: response.output_text.delta\ndata: {\"type\":\"response.completed\"}\n\nevent: response.output_text.delta\ndata: {\"patched\":\"responses\",\"type\":\"response.output_text.delta\"}\n\n"
    );
}

#[test]
fn sse_transformer_applies_v2_current_value_templates() {
    let plan = sse_plan(
        json!({
            "version": 2,
            "api_format": "open_ai_responses",
            "sse": [{
                "event": "response.output_text.delta",
                "json": [{
                    "op": "replace",
                    "path": "/delta",
                    "value": {"$template": "gateway-{{value}}"},
                    "when": {"type": "string"}
                }]
            }]
        }),
        RESPONSES,
    );
    let output = transform_chunks(
        plan,
        &[b"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"],
    );

    assert_eq!(
        output,
        b"data: {\"delta\":\"gateway-hello\",\"type\":\"response.output_text.delta\"}\n\n"
    );
}

#[test]
fn composed_sse_entries_run_template_before_channel_and_reconstruct_multiline_data() {
    let defaults = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "sse": [{"event": "chat.completion.chunk", "json": [{"op": "add", "path": "/metadata/layer", "value": "template"}]}]
        }),
        CHAT,
    )
    .unwrap();
    let channel = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "sse": [{"event": "chat.completion.chunk", "json": [{"op": "replace", "path": "/metadata/layer", "value": "channel"}]}]
        }),
        CHAT,
    )
    .unwrap();
    let output = transform_chunks(
        TransformPlan::compose(&defaults, &channel)
            .unwrap()
            .sse_event_patches()
            .clone(),
        &[
            b": keep\ndata: {\"object\":\"chat.completion.chunk\",\"metadata\":\n",
            b"data: {}}\nunknown: retained\n\n",
        ],
    );

    assert_eq!(
        output,
        b": keep\ndata: {\"metadata\":{\"layer\":\"channel\"},\"object\":\"chat.completion.chunk\"}\nunknown: retained\n\n"
    );
}

#[test]
fn sse_transformer_preserves_non_matching_frames_and_clean_eof_residuals_exactly() {
    let plan = sse_plan(
        json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "sse": [{"event": "chat.completion.chunk", "json": [{"op": "add", "path": "/patched", "value": true}]}]
        }),
        CHAT,
    );
    let passthrough =
        b": comment\nunknown: field\ndata: [DONE]\n\ndata: not-json\n\ndata: [1,2]\n\n";
    let residual = b"data: {\"object\":\"chat.completion.chunk\"}";
    let output = transform_chunks(plan, &[passthrough, residual]);

    assert_eq!(
        output,
        [passthrough.as_slice(), residual.as_slice()].concat()
    );
}

#[test]
fn websocket_event_transform_reuses_responses_sse_selector_without_envelope() {
    let plan = sse_plan(
        json!({
            "version": 1,
            "api_format": "open_ai_responses",
            "sse": [{
                "event": "response.output_text.delta",
                "json": [{"op": "add", "path": "/patched", "value": true}]
            }]
        }),
        RESPONSES,
    );
    assert_eq!(
        apply_websocket_event_plan(
            Bytes::from_static(br#"{"type":"response.output_text.delta","delta":"hello"}"#,),
            &plan,
        )
        .unwrap(),
        Bytes::from_static(
            br#"{"delta":"hello","patched":true,"type":"response.output_text.delta"}"#,
        )
    );
    assert_eq!(
        apply_websocket_event_plan(
            Bytes::from_static(br#"{"type":"response.completed"}"#),
            &plan,
        )
        .unwrap(),
        Bytes::from_static(br#"{"type":"response.completed"}"#)
    );
}

#[test]
fn websocket_event_transform_accepts_payloads_above_sse_frame_ceiling() {
    let plan = sse_plan(
        json!({
            "version": 1,
            "api_format": "open_ai_responses",
            "sse": [{
                "event": "response.output_text.delta",
                "json": [{"op": "add", "path": "/patched", "value": true}]
            }]
        }),
        RESPONSES,
    );
    let large_delta = "a".repeat(SseTransformer::MAX_FRAME_BYTES + 1024);
    let payload = Bytes::from(format!(
        r#"{{"type":"response.output_text.delta","delta":"{large_delta}"}}"#
    ));
    assert!(payload.len() > SseTransformer::MAX_FRAME_BYTES);
    let transformed = apply_websocket_event_plan(payload, &plan).unwrap();
    let parsed: Value = serde_json::from_slice(&transformed).unwrap();
    assert_eq!(parsed["patched"], json!(true));
    assert_eq!(parsed["delta"].as_str().unwrap().len(), large_delta.len());
}

#[test]
fn sse_transformer_rejects_frames_larger_than_its_ceiling() {
    let mut transformer =
        SseTransformer::new(TransformPlan::noop(CHAT).sse_event_patches().clone());

    transformer.push(Bytes::from(vec![b'x'; SseTransformer::MAX_FRAME_BYTES + 1]));
    assert!(matches!(
        transformer.next_frame(),
        Err(TransformApplyError::SseFrameTooLarge)
    ));
}

#[test]
fn sse_transformer_yields_prior_same_chunk_frames_before_a_later_patch_failure() {
    let plan = sse_plan(
        json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "sse": [{
                "event": "chat.completion.chunk",
                "json": [{"op": "replace", "path": "/missing", "value": true}]
            }]
        }),
        CHAT,
    );
    let mut transformer = SseTransformer::new(plan);
    transformer.push(Bytes::from_static(
        b"data: [DONE]\n\ndata: {\"object\":\"chat.completion.chunk\"}\n\n",
    ));

    assert_eq!(
        transformer.next_frame().unwrap(),
        Some(Bytes::from_static(b"data: [DONE]\n\n"))
    );
    assert!(matches!(
        transformer.next_frame(),
        Err(TransformApplyError::PatchFailed)
    ));
}

#[test]
fn response_header_plans_apply_in_layer_order_and_protect_static_and_dynamic_hops() {
    for protected in ["accept-encoding", "content-encoding"] {
        let request_document = json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "request_headers": {"set": {protected: "identity"}}
        });
        assert!(matches!(
            compile_document(&request_document, CHAT),
            Err(TransformCompileError::ProtectedHeader)
        ));
    }

    let template = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "response_headers": {"set": {"x-layer": "template"}}
        }),
        CHAT,
    )
    .unwrap();
    let channel = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "response_headers": {"set": {"x-layer": "channel"}}
        }),
        CHAT,
    )
    .unwrap();
    let plan = TransformPlan::compose(&template, &channel).unwrap();
    let mut headers = HeaderMap::new();
    headers.insert("x-layer", HeaderValue::from_static("upstream"));
    plan.response_headers()
        .apply_to_response(&mut headers)
        .unwrap();
    assert_eq!(headers.get("x-layer").unwrap(), "channel");

    for protected in [
        "content-length",
        "content-type",
        "set-cookie",
        "content-encoding",
        "connection",
    ] {
        let document = json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "response_headers": {"set": {protected: "changed"}}
        });
        assert!(matches!(
            compile_document(&document, CHAT),
            Err(TransformCompileError::ProtectedHeader)
        ));
    }

    let dynamic = compile_document(
        &json!({
            "version": 1,
            "api_format": "open_ai_chat_completions",
            "response_headers": {"set": {"x-upstream-hop": "changed"}}
        }),
        CHAT,
    )
    .unwrap();
    let mut headers = HeaderMap::new();
    headers.insert("connection", HeaderValue::from_static("x-upstream-hop"));
    assert!(matches!(
        dynamic.response_headers().apply_to_response(&mut headers),
        Err(TransformApplyError::ProtectedHeader)
    ));
}

#[test]
fn strip_responses_json_usage_attribution_uses_fast_path_and_preserves_other_fields() {
    let without =
        Bytes::from_static(br#"{"id":"resp_1","usage":{"input_tokens":10,"output_tokens":5}}"#);
    let (out, stripped) = strip_responses_json_usage_attribution(without.clone());
    assert!(!stripped);
    assert!(std::ptr::eq(without.as_ptr(), out.as_ptr()));

    // Mentions "attribution" only in output text, not in usage.
    let decoy = Bytes::from_static(
        br#"{"id":"resp_2","output":[{"text":"\"attribution\" text"}],"usage":{"input_tokens":10,"output_tokens":5}}"#,
    );
    let (out, stripped) = strip_responses_json_usage_attribution(decoy.clone());
    assert!(!stripped);
    assert!(std::ptr::eq(decoy.as_ptr(), out.as_ptr()));

    // Top-level usage.attribution (non-streaming JSON)
    let json_body = Bytes::from(
        serde_json::to_vec(&json!({
            "id": "resp_3",
            "status": "completed",
            "usage": {
                "input_tokens": 100,
                "input_tokens_details": {"cached_tokens": 40},
                "output_tokens": 25,
                "output_tokens_details": {"reasoning_tokens": 5},
                "total_tokens": 125,
                "attribution": {"items": {"a": {"input_tokens": 100}}}
            }
        }))
        .unwrap(),
    );
    let (out, stripped) = strip_responses_json_usage_attribution(json_body);
    assert!(stripped);
    let parsed: Value = serde_json::from_slice(&out).unwrap();
    assert_eq!(parsed["id"], "resp_3");
    assert_eq!(parsed["usage"]["input_tokens"], 100);
    assert_eq!(parsed["usage"]["output_tokens"], 25);
    assert_eq!(parsed["usage"]["input_tokens_details"]["cached_tokens"], 40);
    assert!(parsed["usage"].get("attribution").is_none());

    // Nested response.usage.attribution (WebSocket event)
    let ws_event = Bytes::from(
        serde_json::to_vec(&json!({
            "type": "response.completed",
            "response": {
                "id": "resp_ws",
                "usage": {
                    "input_tokens": 50,
                    "output_tokens": 10,
                    "attribution": {"items": {"x": 1}}
                }
            }
        }))
        .unwrap(),
    );
    let (out, stripped) = strip_responses_json_usage_attribution(ws_event);
    assert!(stripped);
    let parsed: Value = serde_json::from_slice(&out).unwrap();
    assert_eq!(parsed["type"], "response.completed");
    assert_eq!(parsed["response"]["id"], "resp_ws");
    assert_eq!(parsed["response"]["usage"]["input_tokens"], 50);
    assert_eq!(parsed["response"]["usage"]["output_tokens"], 10);
    assert!(parsed["response"]["usage"].get("attribution").is_none());
}

#[test]
fn strip_responses_sse_frame_usage_attribution_strips_only_attribution_and_keeps_fast_path() {
    let delta = Bytes::from_static(
        b"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n",
    );
    let out = strip_responses_sse_frame_usage_attribution(delta.clone());
    assert!(std::ptr::eq(delta.as_ptr(), out.as_ptr()));

    let completed = Bytes::from(format!(
        "event: response.completed\ndata: {}\n\n",
        json!({
            "type": "response.completed",
            "response": {
                "id": "resp_sse",
                "usage": {
                    "input_tokens": 80,
                    "output_tokens": 20,
                    "attribution": {"items": {"k": "v"}}
                }
            }
        })
    ));
    let out = strip_responses_sse_frame_usage_attribution(completed);
    let text = std::str::from_utf8(&out).unwrap();
    assert!(text.starts_with("event: response.completed\ndata: "));
    assert!(text.ends_with("\n\n"));
    let data = text
        .lines()
        .find_map(|line| line.strip_prefix("data: "))
        .unwrap();
    let parsed: Value = serde_json::from_str(data).unwrap();
    assert_eq!(parsed["response"]["id"], "resp_sse");
    assert_eq!(parsed["response"]["usage"]["input_tokens"], 80);
    assert_eq!(parsed["response"]["usage"]["output_tokens"], 20);
    assert!(parsed["response"]["usage"].get("attribution").is_none());
}

#[test]
fn sse_transformer_passthrough_oversized_streams_large_frame_and_resumes_framing() {
    let mut transformer = SseTransformer::new_passthrough_oversized(SseEventPatchPlan::empty(
        ApiFormat::OpenAiResponses,
    ));
    let mut oversized = Vec::with_capacity(SseTransformer::MAX_FRAME_BYTES + 64);
    oversized.extend_from_slice(b"data: ");
    oversized.resize(SseTransformer::MAX_FRAME_BYTES + 16, b'x');
    oversized.extend_from_slice(b"\n\ndata: {\"ok\":true}\n\n");
    transformer.push(Bytes::from(oversized.clone()));

    let mut reassembled = Vec::new();
    let mut frames = Vec::new();
    while let Some(chunk) = transformer.next_frame().unwrap() {
        reassembled.extend_from_slice(&chunk);
        frames.push(chunk);
    }
    assert_eq!(reassembled, oversized);
    assert_eq!(
        frames.last().unwrap(),
        &Bytes::from_static(b"data: {\"ok\":true}\n\n")
    );
}
