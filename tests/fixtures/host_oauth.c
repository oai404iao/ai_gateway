#include "ai_gateway_connector.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define PLUGIN_ID "fixture-oauth"

static AiGatewayOwnedBuffer copy(const void *bytes, size_t size) {
    uint8_t *pointer = malloc(size);
    if (pointer == NULL) abort();
    memcpy(pointer, bytes, size);
    return (AiGatewayOwnedBuffer){pointer, size};
}

static void release(AiGatewayOwnedBuffer buffer) {
    free(buffer.ptr);
}

static int equals(AiGatewayByteSlice input, const char *value) {
    size_t size = strlen(value);
    return input.len == size && memcmp(input.ptr, value, size) == 0;
}

static uint32_t emit(AiGatewayCallOutput *output, const char *metadata) {
    output->metadata = copy(metadata, strlen(metadata));
    return AI_GATEWAY_CONNECTOR_OK;
}

static int read_string(const char *json, const char *key, char *value, size_t size) {
    const char *start = strstr(json, key);
    if (start == NULL) return 0;
    start += strlen(key);
    size_t length = strcspn(start, "\"\\");
    if (length == 0 || length >= size || start[length] != '"') return 0;
    memcpy(value, start, length);
    value[length] = '\0';
    return 1;
}

static int is_urlsafe(const char *value) {
    return value[strspn(value, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_")] == '\0';
}

static uint32_t dispatch(AiGatewayByteSlice command, AiGatewayByteSlice metadata,
                         AiGatewayByteSlice body, AiGatewayCallOutput *output) {
    *output = (AiGatewayCallOutput){0};
    if (equals(command, "attempt.describe/v2")) {
        return emit(output, "{\"auth_mode\":\"host_oauth\",\"capabilities\":{"
                    "\"successful_response_is_sse\":false,\"preserves_affinity_on_failure\":false,"
                    "\"changes_request_body\":false},\"protocols\":[{\"protocol\":\"non_stream\","
                    "\"response\":\"passthrough\"}],"
                    "\"observation\":{\"parser\":\"general\",\"format\":\"open_ai_responses\"}}");
    }
    if (equals(command, "oauth.endpoints/v1")) {
        return emit(output, "{\"result\":{\"issuer\":\"" HOST_OAUTH_ORIGIN "\","
                    "\"token_path\":\"/vendor/token\"}}");
    }
    if (equals(command, "attempt.target")) {
        return emit(output, "{\"url\":\"" HOST_OAUTH_ORIGIN "/v1/responses\"}");
    }
    if (equals(command, "attempt.headers")) {
        return emit(output, "{\"set\":{},\"remove\":[]}");
    }
    if (equals(command, "attempt.body")) {
        if (body.len != 0) output->body = copy(body.ptr, body.len);
        return emit(output, "{}");
    }

    char input[2048], result[2048];
    if (metadata.len >= sizeof(input)) goto invalid;
    if (metadata.len != 0) memcpy(input, metadata.ptr, metadata.len);
    input[metadata.len] = '\0';

    if (equals(command, "oauth.authorize_url/v1")) {
        char challenge[128], state[128];
        if (!read_string(input, "\"challenge\":\"", challenge, sizeof(challenge)) ||
            !read_string(input, "\"state\":\"", state, sizeof(state)) ||
            !is_urlsafe(challenge) || !is_urlsafe(state)) goto invalid;
        snprintf(result, sizeof(result), "{\"result\":\"" HOST_OAUTH_ORIGIN "/authorize?"
                 "state=%s&code_challenge=%s&code_challenge_method=S256\"}", state, challenge);
        return emit(output, result);
    }
    if (equals(command, "oauth.parse_callback/v1")) {
        char callback[512];
        const char prefix[] = HOST_OAUTH_ORIGIN "/callback?code=fixture-code&state=";
        if (!read_string(input, "\"url\":\"", callback, sizeof(callback)) ||
            strncmp(callback, prefix, sizeof(prefix) - 1) != 0) goto invalid;
        const char *state = callback + sizeof(prefix) - 1;
        if (*state == '\0' || !is_urlsafe(state)) goto invalid;
        snprintf(result, sizeof(result), "{\"result\":{\"code\":\"fixture-code\",\"state\":\"%s\"}}", state);
        return emit(output, result);
    }

    int exchange = equals(command, "oauth.exchange_plan/v1");
    if (exchange || equals(command, "oauth.refresh_plan/v1")) {
        char url_path[64], token[128], form[512];
        if (!read_string(input, "\"token_path\":\"", url_path, sizeof(url_path)) ||
            strcmp(url_path, "/vendor/token") != 0) goto invalid;
        if (exchange) {
            char code[32];
            if (!read_string(input, "\"code\":\"", code, sizeof(code)) || !is_urlsafe(code) ||
                !read_string(input, "\"verifier\":\"", token, sizeof(token)) || !is_urlsafe(token)) goto invalid;
            snprintf(form, sizeof(form), "grant_type=authorization_code&code=%s&code_verifier=%s", code, token);
        } else {
            if (!read_string(input, "\"refresh_token\":\"", token, sizeof(token)) || !is_urlsafe(token)) goto invalid;
            snprintf(form, sizeof(form), "grant_type=refresh_token&refresh_token=%s", token);
        }
        snprintf(result, sizeof(result), "{\"result\":{\"method\":\"POST\",\"url\":\"" HOST_OAUTH_ORIGIN "%s\","
                 "\"headers\":{\"content-type\":\"application/x-www-form-urlencoded\"}}}", url_path);
        output->body = copy(form, strlen(form));
        return emit(output, result);
    }
    if (equals(command, "oauth.refresh_parse/v1")) {
        if (strcmp(input, "{\"status\":429}") == 0) {
            return emit(output, "{\"protocol_error\":\"rate_limited\"}");
        }
        if (strcmp(input, "{\"status\":503}") == 0) {
            return emit(output, "{\"protocol_error\":{\"TokenEndpointStatus\":503}}");
        }
    }
    if (equals(command, "oauth.exchange_parse/v1") || equals(command, "oauth.refresh_parse/v1")) {
        if (strcmp(input, "{\"status\":200}") != 0 || body.len == 0 || body.len >= 1024) goto invalid;
        snprintf(result, sizeof(result), "{\"result\":%.*s}", (int)body.len, (const char *)body.ptr);
        return emit(output, result);
    }

invalid:
    emit(output, "{\"code\":\"bad_fixture_input\",\"message\":\"invalid fixture input\"}");
    return AI_GATEWAY_CONNECTOR_ERROR;
}

static const char manifest[] =
    "{\"id\":\"" PLUGIN_ID "\",\"version\":\"1.0.0\",\"protocol_version\":4,\"operations\":[\"responses\"],"
    "\"commands\":[\"attempt.describe/v2\",\"attempt.target\",\"attempt.headers\",\"attempt.body\","
    "\"oauth.endpoints/v1\",\"oauth.authorize_url/v1\",\"oauth.parse_callback/v1\","
    "\"oauth.exchange_plan/v1\",\"oauth.exchange_parse/v1\",\"oauth.refresh_plan/v1\",\"oauth.refresh_parse/v1\"]}";

static const AiGatewayConnectorDescriptor descriptor = {
    AI_GATEWAY_CONNECTOR_ABI_V1,
    sizeof(AiGatewayConnectorDescriptor),
    {(const uint8_t *)manifest, sizeof(manifest) - 1},
    dispatch,
    release,
};

const AiGatewayConnectorDescriptor *ai_gateway_connector_entry_v1(void) {
    return &descriptor;
}
