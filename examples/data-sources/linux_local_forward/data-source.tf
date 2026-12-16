resource "linux_script" "ready" {
  lifecycle_commands {
    create = "true"
    read   = "true"
    delete = "true"
  }
}

# The dependency makes OpenTofu read the data source during apply, and the forward lasts while a resource of this
# provider is still being applied.
data "linux_local_forward" "remote" {
  depends_on = [linux_script.ready]

  remote_host = "127.0.0.1"
  remote_port = 3306
  local_host  = "127.0.0.1"
  local_port  = 3306
}

resource "linux_script" "use_forward" {
  lifecycle_commands {
    create = "true"
    read   = "true"
    delete = "true"
  }

  provisioner "local-exec" {
    command = "mysqladmin --host ${data.linux_local_forward.remote.host} --port ${data.linux_local_forward.remote.port} ping"
  }
}
