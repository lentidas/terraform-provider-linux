provider "linux" {
  host     = "127.0.0.1"
  port     = 22
  # The public key of the host, for example from `ssh-keyscan -t ed25519 <host> | cut -d' ' -f2-`.
  host_key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleExampleExampleExampleExampleExampleEx"
  user     = "root"
  password = "root"
}
