@minLength(32)
@maxLength(32)
type pin = string
@minLength(64)
@maxLength(64)
type sha = string

param documents {
  storage: string
  keyVersion: pin
  workerDigest: sha
}?

param platformGroup string
param environmentName string
param registryName string
param vaultName string
param imageDigest sha
param webuiDigest sha
param admission 'bootstrap' | 'staff' = 'bootstrap'
param versions {
  chat: pin
  database: pin
  session: pin
  oidc: pin
}

resource caller 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' existing = {
  name: 'hhc-ai-api-caller-webui'
}
resource ai 'Microsoft.App/containerApps@2025-07-01' existing = {
  name: 'hhc-ai-api'
}
var vault = 'https://${vaultName}${environment().suffixes.keyvaultDns}/secrets'
var registry = '${registryName}.azurecr.io'
var origin = 'https://ai.alive.org.tw'

var baseSecrets = [
  { name: 'chat', identity: caller.id, keyVaultUrl: '${vault}/hhc-ai-api-webui-token/${versions.chat}' }
  { name: 'database', identity: caller.id, keyVaultUrl: '${vault}/hhc-webui-database-url/${versions.database}' }
  { name: 'session', identity: caller.id, keyVaultUrl: '${vault}/hhc-webui-session/${versions.session}' }
  { name: 'oidc', identity: caller.id, keyVaultUrl: '${vault}/hhc-webui-oidc/${versions.oidc}' }
]

var baseAccountEnv = [
  { name: 'AI_WEBUI_TOKEN', secretRef: 'chat' }
  { name: 'HHC_AI_URL', value: 'https://${ai.properties.configuration.ingress.fqdn}' }
  { name: 'ACCOUNT_CLIENT_SECRET', secretRef: 'oidc' }
  { name: 'WEBUI_ADMISSION', value: admission }
  { name: 'WEBUI_URL', value: origin }
]

var baseContainers = [
  {
    name: 'account'
    image: '${registry}/hhc-ai-api@sha256:${imageDigest}'
    args: ['webui-auth']
    resources: { cpu: json('0.25'), memory: '0.5Gi' }
    env: concat(
      baseAccountEnv,
      documents == null
        ? []
        : [
            { name: 'AZURE_CLIENT_ID', value: caller.properties.clientId }
            { name: 'DOCUMENT_STORAGE', value: documents!.storage }
            { name: 'DOCUMENT_DATA_KEY', secretRef: 'document-key' }
          ]
    )
  }
  {
    name: 'chat'
    image: '${registry}/hhc-ai-webui@sha256:${webuiDigest}'
    resources: { cpu: json('1.5'), memory: '3Gi' }
    env: [
      { name: 'WEBUI_URL', value: origin }
      { name: 'HOST', value: '127.0.0.1' }
      { name: 'ENABLE_FUNCTIONS', value: 'false' }
      { name: 'ENABLE_TOOL_SERVERS', value: 'false' }
      { name: 'ENABLE_AUTOMATIONS', value: 'false' }
      { name: 'ENABLE_CODE_INTERPRETER', value: 'false' }
      { name: 'ENABLE_CODE_EXECUTION', value: 'false' }
      { name: 'WEBUI_SECRET_KEY', secretRef: 'session' }
      { name: 'DATABASE_URL', secretRef: 'database' }
      { name: 'VECTOR_DB', value: 'pgvector' }
      { name: 'OPENAI_API_KEYS', value: 'local-only' }
      { name: 'OPENAI_API_BASE_URLS', value: 'http://127.0.0.1:8082' }
      { name: 'WEBUI_AUTH', value: 'true' }
      { name: 'ENABLE_SIGNUP', value: 'false' }
      { name: 'ENABLE_INITIAL_ADMIN_SIGNUP', value: 'false' }
      { name: 'ENABLE_LOGIN_FORM', value: 'false' }
      { name: 'ENABLE_PASSWORD_AUTH', value: 'true' }
      { name: 'ENABLE_API_KEYS', value: 'false' }
      { name: 'ENABLE_TETHER', value: 'false' }
      { name: 'USER_PERMISSIONS_FEATURES_TETHER', value: 'false' }
      { name: 'ENABLE_DIRECT_CONNECTIONS', value: 'false' }
      { name: 'ENABLE_OPENAI_API_PASSTHROUGH', value: 'false' }
      { name: 'ENABLE_OLLAMA_API', value: 'false' }
      { name: 'ENABLE_OPENAI_API', value: 'true' }
      { name: 'ENABLE_PERSISTENT_CONFIG', value: 'false' }
      { name: 'OFFLINE_MODE', value: 'true' }
      { name: 'HF_HUB_OFFLINE', value: '1' }
      { name: 'ENABLE_WEBSOCKET_SUPPORT', value: 'false' }
      { name: 'ENABLE_PLUGINS', value: 'false' }
      { name: 'ENABLE_TOOLS', value: 'false' }
      { name: 'ENABLE_WEB_SEARCH', value: 'false' }
      { name: 'ENABLE_MEMORIES', value: 'false' }
      { name: 'ENABLE_ADMIN_CHAT_ACCESS', value: 'false' }
      { name: 'ENABLE_TITLE_GENERATION', value: 'false' }
      { name: 'ENABLE_FOLLOW_UP_GENERATION', value: 'false' }
      { name: 'ENABLE_TAGS_GENERATION', value: 'false' }
      { name: 'ENABLE_AUTOCOMPLETE_GENERATION', value: 'false' }
      { name: 'ENABLE_IMAGE_GENERATION', value: 'false' }
      { name: 'ENABLE_VIDEO_GENERATION', value: 'false' }
      { name: 'ENABLE_PROFILE_IMAGE_URL_FORWARDING', value: 'false' }
      { name: 'USER_PERMISSIONS_CHAT_FILE_UPLOAD', value: 'false' }
      { name: 'USER_PERMISSIONS_CHAT_WEB_UPLOAD', value: 'false' }
      { name: 'USER_PERMISSIONS_CHAT_PARAMS', value: 'false' }
      { name: 'USER_PERMISSIONS_CHAT_CONTINUE_RESPONSE', value: 'false' }
      { name: 'DEFAULT_MODEL_METADATA', value: '{"capabilities":{"builtin_tools":false,"vision":false,"file_upload":false}}' }
      { name: 'DEFAULT_MODEL_PARAMS', value: '{"function_calling":"native"}' }
      { name: 'ENABLE_CHANNELS', value: 'false' }
      { name: 'USER_PERMISSIONS_WORKSPACE_SKILLS_ACCESS', value: 'true' }
      { name: 'USER_PERMISSIONS_CHAT_MULTIPLE_MODELS', value: 'false' }
      { name: 'DEFAULT_MODELS', value: 'hhc-chat' }
      { name: 'USER_PERMISSIONS_CHAT_SHARE', value: 'false' }
      { name: 'USER_PERMISSIONS_CHAT_TEMPORARY_ENFORCED', value: 'true' }
      { name: 'USER_PERMISSIONS_FEATURES_WEB_SEARCH', value: 'false' }
      { name: 'USER_PERMISSIONS_FEATURES_CODE_INTERPRETER', value: 'false' }
      { name: 'DEFAULT_USER_ROLE', value: 'pending' }
      { name: 'WEBUI_AUTH_TRUSTED_EMAIL_HEADER', value: 'X-Staff-Email' }
      { name: 'WEBUI_AUTH_TRUSTED_ROLE_HEADER', value: 'X-Staff-Role' }
      { name: 'WEBUI_SESSION_COOKIE_SECURE', value: 'true' }
      { name: 'WEBUI_AUTH_COOKIE_SECURE', value: 'true' }
      { name: 'JWT_EXPIRES_IN', value: '15m' }
      { name: 'DATABASE_POOL_SIZE', value: '3' }
      { name: 'DATABASE_POOL_MAX_OVERFLOW', value: '1' }
      { name: 'UVICORN_WORKERS', value: '1' }
      { name: 'GLOBAL_LOG_LEVEL', value: 'WARNING' }
      { name: 'SCARF_NO_ANALYTICS', value: 'true' }
      { name: 'DO_NOT_TRACK', value: 'true' }
      { name: 'ANONYMIZED_TELEMETRY', value: 'false' }
    ]
  }
]

resource webui 'Microsoft.App/containerApps@2025-07-01' = {
  name: 'hhc-webui'
  location: resourceGroup().location
  identity: {
    type: 'UserAssigned'
    userAssignedIdentities: { '${caller.id}': {} }
  }
  properties: {
    managedEnvironmentId: resourceId(platformGroup, 'Microsoft.App/managedEnvironments', environmentName)
    workloadProfileName: 'Consumption'
    configuration: {
      ingress: { external: false, allowInsecure: false, targetPort: 8081, transport: 'http' }
      activeRevisionsMode: 'Single'
      registries: [{ server: registry, identity: caller.id }]
      secrets: concat(
        baseSecrets,
        documents == null
          ? []
          : [
              {
                name: 'document-key'
                identity: caller.id
                keyVaultUrl: '${vault}/hhc-webui-document-key/${documents!.keyVersion}'
              }
            ]
      )
    }
    template: {
      scale: { minReplicas: 1, maxReplicas: 1 }
      containers: concat(
        baseContainers,
        documents == null
          ? []
          : [
              {
                name: 'document-worker'
                image: '${registry}/hhc-ai-documents@sha256:${documents!.workerDigest}'
                resources: { cpu: json('0.5'), memory: '1Gi' }
              }
            ]
      )
    }
  }
}
