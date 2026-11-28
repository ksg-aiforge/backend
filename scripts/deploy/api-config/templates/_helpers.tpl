{{- define "ai-forge-api.safe-config" -}}
cockroach:
  host: {{ required "cockroach.host is required" .Values.cockroach.host | quote }}
  port: {{ default 26257 .Values.cockroach.port }}
  database: {{ required "cockroach.database is required" .Values.cockroach.database | quote }}
  sslMode: verify-full
  caCert: /var/run/ai-forge/cockroach/ca.crt
  userFile: /var/run/ai-forge/cockroach/username
  passwordFile: /var/run/ai-forge/cockroach/password
{{- with .Values.cockroach.connectTimeout }}
  connectTimeout: {{ . | quote }}
{{- end }}
{{- with .Values.cockroach.statementTimeout }}
  statementTimeout: {{ . | quote }}
{{- end }}
{{- with .Values.cockroach.maxOpenConns }}
  maxOpenConns: {{ . }}
{{- end }}
{{- with .Values.cockroach.maxIdleConns }}
  maxIdleConns: {{ . }}
{{- end }}
{{- with .Values.cockroach.connMaxLifetime }}
  connMaxLifetime: {{ . | quote }}
{{- end }}
{{- with .Values.cockroach.connMaxIdleTime }}
  connMaxIdleTime: {{ . | quote }}
{{- end }}

{{- with .Values.s3 }}
s3:
  endpoint: {{ required "s3.endpoint is required" .endpoint | quote }}
  bucket: {{ required "s3.bucket is required" .bucket | quote }}
  useSsl: {{ default false .useSsl }}
  readinessProbeKey: {{ .readinessProbeKey | quote }}
  accessKeyIdFile: /var/run/ai-forge/procurement-s3/accessKeyId
  secretAccessKeyFile: /var/run/ai-forge/procurement-s3/secretAccessKey
{{- end }}

api:
  address: :8080
  allowedOrigins:
    - https://softline.ksg.rocks
  defaultUserName: Менеджер
  readTimeout: 10s
  idleTimeout: 60s
  maxReceiveBytes: 4194304
  maxSendBytes: 67108864
  requireVersionSettings: true

health:
  address: :8081
  readTimeout: 5s
  writeTimeout: 10s
  idleTimeout: 30s

metrics:
  address: :9090
  readTimeout: 5s
  writeTimeout: 10s
  idleTimeout: 30s

llmStages:
{{- range $name := list "procurementQualification" "procurementMatchExtract" "procurementMatchQuery" "procurementMatchSelect" }}
{{- $stage := index $.Values.llmStages $name }}
  {{ $name }}:
    provider: {{ required (printf "llmStages.%s.provider is required" $name) $stage.provider | quote }}
    model: {{ required (printf "llmStages.%s.model is required" $name) $stage.model | quote }}
    reasoning: {{ required (printf "llmStages.%s.reasoning is required" $name) $stage.reasoning | quote }}
    maxTokens: {{ required (printf "llmStages.%s.maxTokens is required" $name) $stage.maxTokens }}
{{- end }}

meilisearch:
  index: {{ required "meilisearch.index is required" .Values.meilisearch.index | quote }}
  embedder: {{ required "meilisearch.embedder is required" .Values.meilisearch.embedder | quote }}
  templateBytes: {{ required "meilisearch.templateBytes is required" .Values.meilisearch.templateBytes }}
  limit: {{ required "meilisearch.limit is required" .Values.meilisearch.limit }}
  expandBelow: {{ required "meilisearch.expandBelow is required" .Values.meilisearch.expandBelow }}
{{- end -}}
