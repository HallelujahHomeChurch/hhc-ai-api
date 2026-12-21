@minLength(32)
@maxLength(32)
type pin = string
@minLength(64)
@maxLength(64)
type sha = string

param platformGroup string
param environmentName string
param registryName string
param vaultName string
param imageDigest sha
param modelAccount string
param routes object
// Raw validated JSON keeps workload keys intact. Empty omits the setting entirely.
param budgetJson string = ''
// Monthly shared ceilings in micro-USD. Changes require a reviewed release.
var openAIAllowance = 10000000
var azureAllowance = 5000000
param activate bool = false
param versions {
  migrate: pin
  database: pin
  openai: pin
  proxy: pin
  line: pin
  cms: pin
  assistant: pin
  pdf: pin
  eval: pin
  embedding: pin
  webui: pin
}

resource runtime 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' existing = {
  name: 'hhc-ai-api-runtime'
}
resource migration 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' existing = {
  name: 'hhc-ai-api-migrate'
}

var environmentId = resourceId(platformGroup, 'Microsoft.App/managedEnvironments', environmentName)
var registry = '${registryName}.azurecr.io'
var image = '${registry}/hhc-ai-api@sha256:${imageDigest}'
var vault = 'https://${vaultName}${environment().suffixes.keyvaultDns}/secrets'
var bindings = [
  { id: 'database', env: 'AI_DATABASE_URL', uri: '${vault}/hhc-ai-api-runtime-database-url/${versions.database}' }
  { id: 'openai', env: 'AI_OPENAI_API_KEY', uri: '${vault}/hhc-line-harness-openai-key/${versions.openai}' }
  { id: 'proxy', env: 'AI_OPENAI_PROXY_URL', uri: '${vault}/hhc-line-harness-openai-proxy/${versions.proxy}' }
  { id: 'line', env: 'AI_LINE_TOKEN', uri: '${vault}/hhc-ai-api-line-token/${versions.line}' }
  { id: 'cms', env: 'AI_CMS_TOKEN', uri: '${vault}/hhc-ai-api-cms-token/${versions.cms}' }
  { id: 'assistant', env: 'AI_ASSISTANT_TOKEN', uri: '${vault}/hhc-ai-api-assistant-token/${versions.assistant}' }
  { id: 'pdf', env: 'AI_PDF_TOKEN', uri: '${vault}/hhc-ai-api-pdf-token/${versions.pdf}' }
  { id: 'eval', env: 'AI_EVAL_TOKEN', uri: '${vault}/hhc-ai-api-eval-token/${versions.eval}' }
  { id: 'embedding', env: 'AI_EMBEDDING_TOKEN', uri: '${vault}/hhc-ai-api-embedding-token/${versions.embedding}' }
  { id: 'webui', env: 'AI_WEBUI_TOKEN', uri: '${vault}/hhc-ai-api-webui-token/${versions.webui}' }
]
var secretEnv = [for binding in bindings: { name: binding.env, secretRef: binding.id }]

resource migrate 'Microsoft.App/jobs@2025-07-01' = if (!activate) {
  name: 'hhc-ai-api-migrate'
  location: resourceGroup().location
  identity: {
    type: 'UserAssigned'
    userAssignedIdentities: { '${migration.id}': {} }
  }
  properties: {
    environmentId: environmentId
    workloadProfileName: 'Consumption'
    configuration: {
      triggerType: 'Manual'
      replicaTimeout: 120
      replicaRetryLimit: 0
      manualTriggerConfig: { parallelism: 1, replicaCompletionCount: 1 }
      registries: [{ server: registry, identity: migration.id }]
      secrets: [
        { name: 'database', identity: migration.id, keyVaultUrl: '${vault}/hhc-ai-api-migrate-database-url/${versions.migrate}' }
      ]
    }
    template: {
      containers: [
        {
          name: 'migrate'
          image: image
          args: ['migrate']
          env: [{ name: 'AI_DATABASE_URL', secretRef: 'database' }]
          resources: { cpu: json('0.25'), memory: '0.5Gi' }
        }
      ]
    }
  }
}

resource api 'Microsoft.App/containerApps@2025-07-01' = if (activate) {
  name: 'hhc-ai-api'
  location: resourceGroup().location
  identity: {
    type: 'UserAssigned'
    userAssignedIdentities: { '${runtime.id}': {} }
  }
  properties: {
    managedEnvironmentId: environmentId
    workloadProfileName: 'Consumption'
    configuration: {
      activeRevisionsMode: 'Single'
      ingress: { external: false, allowInsecure: false, targetPort: 8080, transport: 'http' }
      registries: [{ server: registry, identity: runtime.id }]
      secrets: [for binding in bindings: {
        name: binding.id
        keyVaultUrl: binding.uri
        identity: runtime.id
      }]
    }
    template: {
      scale: { minReplicas: 1, maxReplicas: 2 }
      containers: [
        {
          name: 'inference'
          image: image
          resources: { cpu: json('0.5'), memory: '1Gi' }
          env: concat(secretEnv, [
            { name: 'AZURE_CLIENT_ID', value: runtime.properties.clientId }
            { name: 'AI_AZURE_ENDPOINT', value: 'https://${modelAccount}.openai.azure.com' }
            { name: 'AI_AZURE_POLICY', value: 'hhc-cms-translation-v1' }
            { name: 'AI_ROUTES_JSON', value: string(routes) }
            { name: 'AI_OPENAI_MONTHLY_MICROS', value: string(openAIAllowance) }
            { name: 'AI_AZURE_MONTHLY_MICROS', value: string(azureAllowance) }
          ], empty(budgetJson) ? [] : [{ name: 'AI_BUDGET_JSON', value: budgetJson }])
          probes: [
            { type: 'Liveness', httpGet: { path: '/healthz', port: 8080 }, periodSeconds: 15 }
            { type: 'Readiness', httpGet: { path: '/readyz', port: 8080 }, periodSeconds: 5, timeoutSeconds: 3 }
          ]
        }
      ]
    }
  }
}

