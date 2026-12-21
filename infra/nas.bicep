@minLength(64)
@maxLength(64)
param imageDigest string
param relay string
param versions object

resource probe 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' existing = {
  name: 'hhc-ai-api-nas-probe'
}

var bindings = [
  { name: 'server-ca', path: 'server-ca.pem' }
  { name: 'client-cert', path: 'client.pem' }
  { name: 'client-key', path: 'client.key' }
]
var vault = 'https://alive-vault${environment().suffixes.keyvaultDns}/secrets'

resource job 'Microsoft.App/jobs@2025-07-01' = {
  name: 'hhc-ai-api-nas-probe'
  location: resourceGroup().location
  identity: {
    type: 'UserAssigned'
    userAssignedIdentities: { '${probe.id}': {} }
  }
  properties: {
    environmentId: resourceId('alive', 'Microsoft.App/managedEnvironments', 'alive-env')
    workloadProfileName: 'Consumption'
    configuration: {
      triggerType: 'Manual'
      replicaTimeout: 60
      replicaRetryLimit: 0
      manualTriggerConfig: { parallelism: 1, replicaCompletionCount: 1 }
      identitySettings: [{ identity: probe.id, lifecycle: 'None' }]
      registries: [{ server: 'alive.azurecr.io', identity: probe.id }]
      secrets: [for b in bindings: {
        name: b.name
        identity: probe.id
        keyVaultUrl: '${vault}/hhc-webui-nas-${b.name}/${versions[b.name]}'
      }]
    }
    template: {
      volumes: [{
        name: 'relay'
        storageType: 'Secret'
        secrets: [for b in bindings: { secretRef: b.name, path: b.path }]
      }]
      containers: [{
        name: 'probe'
        image: 'alive.azurecr.io/hhc-ai-api@sha256:${imageDigest}'
        args: ['nas-ready']
        env: [{ name: 'NAS_RELAY_IP', value: relay }]
        volumeMounts: [{ volumeName: 'relay', mountPath: '/run/secrets/nas-relay' }]
        resources: { cpu: json('0.25'), memory: '0.5Gi' }
      }]
    }
  }
}
