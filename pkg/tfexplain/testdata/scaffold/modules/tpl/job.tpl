ENV=${var.env}
UPLOAD_TO_S3=${var.upload_to_s3}
ALLOWED_ISSUERS='${var.auth.allowed_issuers}'
%{ if var.source != null }
SOURCE='${var.source}'
%{ endif }
