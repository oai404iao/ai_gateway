#ifndef AI_GATEWAY_CONNECTOR_H
#define AI_GATEWAY_CONNECTOR_H

#include <stdint.h>

#define AI_GATEWAY_CONNECTOR_ABI_V1 1u
#define AI_GATEWAY_CONNECTOR_OK 0u
#define AI_GATEWAY_CONNECTOR_ERROR 1u
#define AI_GATEWAY_CONNECTOR_PANIC 2u
#define AI_GATEWAY_CONNECTOR_INVALID 3u

typedef struct {
    const uint8_t *ptr;
    uint64_t len;
} AiGatewayByteSlice;

typedef struct {
    uint8_t *ptr;
    uint64_t len;
} AiGatewayOwnedBuffer;

typedef struct {
    AiGatewayOwnedBuffer metadata;
    AiGatewayOwnedBuffer body;
} AiGatewayCallOutput;

typedef uint32_t (*AiGatewayDispatch)(
    AiGatewayByteSlice command,
    AiGatewayByteSlice metadata,
    AiGatewayByteSlice body,
    AiGatewayCallOutput *output
);
typedef void (*AiGatewayFreeBuffer)(AiGatewayOwnedBuffer buffer);

typedef struct {
    uint32_t abi_version;
    uint32_t struct_size;
    AiGatewayByteSlice manifest;
    AiGatewayDispatch dispatch;
    AiGatewayFreeBuffer free_buffer;
} AiGatewayConnectorDescriptor;

#define AI_GATEWAY_OBSERVER_ABI_V1 1u
#define AI_GATEWAY_OBSERVER_BYTES 0u
#define AI_GATEWAY_OBSERVER_WEBSOCKET 1u
#define AI_GATEWAY_OBSERVER_EOF 2u

/* One handle per attempt. Calls are serialized but may move between threads. */
typedef void *(*AiGatewayObserverOpen)(AiGatewayByteSlice start_json);
/* Borrow input for this call. Output is borrowed until the next push or close. */
typedef uint32_t (*AiGatewayObserverPush)(
    void *handle,
    uint32_t kind,
    AiGatewayByteSlice input,
    AiGatewayByteSlice *output
);
typedef void (*AiGatewayObserverClose)(void *handle);

typedef struct {
    uint32_t abi_version;
    uint32_t struct_size;
    AiGatewayObserverOpen open;
    AiGatewayObserverPush push;
    AiGatewayObserverClose close;
} AiGatewayObserverDescriptor;

#ifdef __cplusplus
extern "C" {
#endif
const AiGatewayConnectorDescriptor *ai_gateway_connector_entry_v1(void);
/* Required only for a native observation plan. */
const AiGatewayObserverDescriptor *ai_gateway_connector_observer_v1(void);
#ifdef __cplusplus
}
#endif

#endif
