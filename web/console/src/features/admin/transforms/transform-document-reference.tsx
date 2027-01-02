import { CircleAlert, WandSparkles } from "lucide-react";
import type { ApiFormat } from "@/api/types";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { useI18n } from "@/app/i18n";

export function TransformDocumentReference({
  apiFormat,
  allowRequestJson,
  allowStreaming,
  onApply,
}: {
  apiFormat: ApiFormat;
  allowRequestJson: boolean;
  allowStreaming: boolean;
  onApply: (example: Record<string, unknown>) => void;
}) {
  const { t } = useI18n();
  const requestHeaderExample = {
    version: 1,
    api_format: apiFormat,
    request_headers: {
      set: {
        "x-gateway-source": "console",
      },
    },
  };
  const proxyHeaderFilterExample = {
    version: 1,
    api_format: apiFormat,
    request_headers: {
      remove: [
        "forwarded",
        "via",
        "x-forwarded-for",
        "x-forwarded-host",
        "x-forwarded-proto",
        "x-forwarded-port",
        "x-real-ip",
        "x-client-ip",
        "x-original-forwarded-for",
        "true-client-ip",
        "cf-connecting-ip",
        "cf-connecting-ipv6",
        "cf-pseudo-ipv4",
        "cf-ipcountry",
        "cf-ray",
        "cf-visitor",
      ],
    },
  };
  const requestBodyExample = {
    version: 1,
    api_format: apiFormat,
    request_json: [
      {
        op: "replace",
        path: "/temperature",
        value: 0.2,
      },
    ],
  };
  const arrayRewriteExample = {
    version: 2,
    api_format: apiFormat,
    request_json: [
      {
        op: "array_prepend",
        path: "/messages",
        value: {
          role: "system",
          content: "Follow the gateway policy.",
        },
        when: {
          type: "array",
        },
      },
    ],
  };
  const currentValueExample = {
    version: 2,
    api_format: apiFormat,
    request_json: [
      {
        op: "replace",
        path: "/metadata",
        value: {
          original: {
            $ref: "current",
          },
          gateway: "console",
        },
        when: {
          type: "object",
        },
      },
    ],
  };
  const conditionalMergeExample = {
    version: 2,
    api_format: apiFormat,
    request_json: [
      {
        op: "merge",
        path: "/metadata",
        value: {
          gateway: "console",
        },
        when: {
          type: "object",
        },
      },
    ],
  };
  const responseHeaderExample = {
    version: 1,
    api_format: apiFormat,
    response_headers: {
      set: {
        "x-gateway-transform": "enabled",
      },
    },
  };
  const event = {
    open_ai_chat_completions: "chat.completion.chunk",
    anthropic_messages: "content_block_delta",
    gemini_generate_content: "generateContent.chunk",
    open_ai_responses: "response.output_text.delta",
    open_ai_images: null,
  }[apiFormat];
  const responseBodyExample = {
    version: 1,
    api_format: apiFormat,
    sse: event
      ? [
          {
            event,
            json: [
              {
                op: "add",
                path:
                  apiFormat === "open_ai_chat_completions"
                    ? "/choices/0/delta/gateway_trace"
                    : "/gateway_trace",
                value: "proxied",
              },
            ],
          },
        ]
      : [],
  };
  return (
    <>
      <Alert>
        <CircleAlert />
        <AlertTitle>{t("Transform rule limits")}</AlertTitle>
        <AlertDescription>
          {t(
            "Request rules cannot change authorization, cookies, host, content length, content encoding, accept encoding, model, or stream. Response rules cannot change content type, content length, encoding, or cookies. Hop-by-hop headers are always protected.",
          )}
        </AlertDescription>
      </Alert>
      <Alert>
        <CircleAlert />
        <AlertTitle>{t("Response-body scope")}</AlertTitle>
        <AlertDescription>
          {t(
            "Response-body patches run only for the listed streaming SSE events. They do not buffer or rewrite ordinary non-streaming JSON responses.",
          )}
        </AlertDescription>
      </Alert>
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        <ReferenceExample
          title={t("Request header example")}
          description={t("Add an upstream marker without touching protected credentials.")}
          document={requestHeaderExample}
          onApply={onApply}
        />
        <ReferenceExample
          title={t("Proxy and CDN header filter template")}
          description={t(
            "Remove forwarding metadata commonly added by CDNs, Caddy, and nginx. Review the list if your upstream relies on proxy headers.",
          )}
          document={proxyHeaderFilterExample}
          onApply={onApply}
        />
        {allowRequestJson && (
          <>
            <ReferenceExample
              title={t("Request body example")}
              description={t("Replace a value that the client request already contains.")}
              document={requestBodyExample}
              onApply={onApply}
            />
            <ReferenceExample
              title={t("Array rewrite example")}
              description={t("Prepend a system message only when the target path is an array.")}
              document={arrayRewriteExample}
              onApply={onApply}
            />
            <ReferenceExample
              title={t("Current-value reference example")}
              description={t("Keep the original target value inside a replacement object.")}
              document={currentValueExample}
              onApply={onApply}
            />
            <ReferenceExample
              title={t("Conditional merge example")}
              description={t("Shallow-merge safe metadata only when the target is an object.")}
              document={conditionalMergeExample}
              onApply={onApply}
            />
          </>
        )}
        <ReferenceExample
          title={t("Response header example")}
          description={t("Expose a safe marker to clients in the upstream response.")}
          document={responseHeaderExample}
          onApply={onApply}
        />
        {allowStreaming && (
          <ReferenceExample
            title={t("Streaming response example")}
            description={t("Add a non-envelope field to a supported streaming event.")}
            document={responseBodyExample}
            onApply={onApply}
          />
        )}
      </div>
    </>
  );
}

function ReferenceExample({
  title,
  description,
  document,
  onApply,
}: {
  title: string;
  description: string;
  document: Record<string, unknown>;
  onApply: (example: Record<string, unknown>) => void;
}) {
  const { t } = useI18n();
  return (
    <Card>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
        <CardDescription>{description}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <pre className="overflow-x-auto rounded-lg border p-3 font-mono text-xs">
          {JSON.stringify(document, null, 2)}
        </pre>
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="self-start"
          onClick={() => onApply(document)}
        >
          <WandSparkles data-icon="inline-start" />
          {t("Apply example")}
        </Button>
      </CardContent>
    </Card>
  );
}
