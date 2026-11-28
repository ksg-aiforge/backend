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

{{- /*
  The cascade settings decide the version of qualification results, so the API must see them
  (not prices, not keys). Only the keys that are present are written: the Go defaults fill the rest.
*/}}
{{- $procurement := default dict .Values.procurement }}
{{- $qualification := default dict $procurement.qualification }}
{{- $subject := default dict $qualification.subjectFirst }}
{{- if $subject }}
procurement:
  qualification:
    subjectFirst:
{{- if hasKey $subject "enabled" }}
      enabled: {{ $subject.enabled }}
{{- end }}
{{- with $subject.reasoning }}
      reasoning: {{ . | quote }}
{{- end }}
{{- with $subject.maxTokens }}
      maxTokens: {{ . }}
{{- end }}
{{- with $subject.secondStage }}
      secondStage:
{{- if hasKey . "enabled" }}
        enabled: {{ .enabled }}
{{- end }}
{{- with .model }}
        model: {{ . | quote }}
{{- end }}
{{- with .reasoning }}
        reasoning: {{ . | quote }}
{{- end }}
{{- with .maxTokens }}
        maxTokens: {{ . }}
{{- end }}
{{- end }}
{{- end }}

meilisearch:
  index: {{ required "meilisearch.index is required" .Values.meilisearch.index | quote }}
  embedder: {{ required "meilisearch.embedder is required" .Values.meilisearch.embedder | quote }}
  templateBytes: {{ required "meilisearch.templateBytes is required" .Values.meilisearch.templateBytes }}
  limit: {{ required "meilisearch.limit is required" .Values.meilisearch.limit }}
  expandBelow: {{ required "meilisearch.expandBelow is required" .Values.meilisearch.expandBelow }}
{{- end -}}
