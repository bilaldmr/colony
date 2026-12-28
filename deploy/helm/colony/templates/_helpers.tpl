{{- define "colony.image" -}}
{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end -}}

{{- define "colony.claim" -}}
{{ .Values.persistence.existingClaim | default "colony-data" }}
{{- end -}}

{{/* The CLI's pod (dict "root" $ "command" list): the data volume, /etc/colony and the audit log on the volume. */}}
{{- define "colony.pod" -}}
serviceAccountName: colony
containers:
  - name: colony
    image: {{ include "colony.image" .root | quote }}
    imagePullPolicy: {{ .root.Values.image.pullPolicy }}
    securityContext:
      allowPrivilegeEscalation: false
      seccompProfile:
        type: RuntimeDefault
    command:
      {{- toYaml .command | nindent 6 }}
    volumeMounts:
      - name: data
        mountPath: /srv/colony
      - name: data
        mountPath: /var/log/colony
        subPath: audit
      - name: etc
        mountPath: /etc/colony
        readOnly: true
volumes:
  - name: data
    persistentVolumeClaim:
      claimName: {{ include "colony.claim" .root }}
  - name: etc
    projected:
      defaultMode: 0400
      sources:
        - configMap:
            name: colony-config
        {{- if not .root.Values.db.auth }}
        - secret:
            name: colony-db-root
            items:
              - key: value
                path: db_root
        {{- end }}
        {{- with .root.Values.backupCredentialsSecret }}
        - secret:
            name: {{ . }}
        {{- end }}
{{- end -}}
